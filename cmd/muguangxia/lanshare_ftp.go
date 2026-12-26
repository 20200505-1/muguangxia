package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// 这一份是 FTP 那半边：只实现手机文件管理器会用到的那几条命令。
// 够用的标准是——能列目录、能进去、能下载、能上传、能改名删文件，
// 用不用被动模式都行（手机基本都走 PASV）。

// serveFTP 接连接，每条连接一个协程。
func (s *lanShare) serveFTP(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go newFTPConn(s, conn).serve()
	}
}

type ftpConn struct {
	s      *lanShare
	conn   net.Conn
	r      *bufio.Reader
	w      *bufio.Writer
	cwd    string
	rest   int64
	pasv   net.Listener
	rename string
	authed bool
	ip     string
}

func newFTPConn(s *lanShare, conn net.Conn) *ftpConn {
	ip := ""
	if host, _, err := net.SplitHostPort(conn.RemoteAddr().String()); err == nil {
		ip = host
	}
	return &ftpConn{
		s:    s,
		conn: conn,
		r:    bufio.NewReaderSize(conn, 8<<10),
		w:    bufio.NewWriterSize(conn, 8<<10),
		cwd:  "/",
		ip:   ip,
	}
}

func (c *ftpConn) serve() {
	defer func() {
		c.closePasv()
		_ = c.conn.Close()
	}()
	c.reply("220 幕光匣 局域网共享 已就绪")
	for {
		_ = c.conn.SetReadDeadline(time.Now().Add(30 * time.Minute))
		line, err := c.r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			continue
		}
		cmd, arg := line, ""
		if i := strings.IndexByte(line, ' '); i > 0 {
			cmd, arg = line[:i], strings.TrimSpace(line[i+1:])
		}
		if !c.handle(strings.ToUpper(cmd), arg) {
			return
		}
	}
}

func (c *ftpConn) reply(text string) {
	_, _ = c.w.WriteString(text + "\r\n")
	_ = c.w.Flush()
}

func (c *ftpConn) replyLines(code int, lines []string) {
	_, _ = fmt.Fprintf(c.w, "%d-%s\r\n", code, lines[0])
	for _, line := range lines[1:] {
		_, _ = c.w.WriteString(" " + line + "\r\n")
	}
	_, _ = fmt.Fprintf(c.w, "%d End\r\n", code)
	_ = c.w.Flush()
}

// handle 返回 false 就断开这条连接。
func (c *ftpConn) handle(cmd, arg string) bool {
	switch cmd {
	case "USER":
		c.reply("331 密码随便填，留空也行")
		return true
	case "PASS":
		c.authed = true
		c.reply("230 登录成功，目录是「" + shareFolderName + "」")
		return true
	case "SYST":
		c.reply("215 UNIX Type: L8")
		return true
	case "FEAT":
		c.replyLines(211, []string{"Features:", "UTF8", "SIZE", "MDTM", "REST STREAM", "EPSV", "MLST type*;size*;modify*;"})
		return true
	case "OPTS":
		c.reply("200 OK")
		return true
	case "NOOP":
		c.reply("200 OK")
		return true
	case "QUIT":
		c.reply("221 再见")
		return false
	case "TYPE":
		c.reply("200 类型已设置")
		return true
	case "MODE", "STRU":
		c.reply("200 OK")
		return true
	case "PWD", "XPWD":
		c.reply(fmt.Sprintf(`257 "%s"`, c.cwd))
		return true
	case "CWD", "XCWD":
		target, _, err := c.resolve(arg)
		if err != nil {
			c.reply("550 没有这个目录")
			return true
		}
		if info, statErr := os.Stat(target); statErr != nil || !info.IsDir() {
			c.reply("550 没有这个目录")
			return true
		}
		c.cwd = c.virtual(arg, true)
		c.reply("250 目录已切换")
		return true
	case "CDUP", "XCUP":
		c.cwd = path.Dir(c.cwd)
		c.reply("250 回到上一层")
		return true
	case "PASV":
		port, err := c.openPasv()
		if err != nil {
			c.reply("425 开不了数据端口")
			return true
		}
		local := c.conn.LocalAddr().(*net.TCPAddr).IP.To4()
		if local == nil {
			_ = c.pasv.Close()
			c.pasv = nil
			c.reply("425 开不了数据端口")
			return true
		}
		c.reply(fmt.Sprintf("227 Entering Passive Mode (%d,%d,%d,%d,%d,%d)",
			local[0], local[1], local[2], local[3], port>>8, port&0xff))
		return true
	case "EPSV":
		port, err := c.openPasv()
		if err != nil {
			c.reply("425 开不了数据端口")
			return true
		}
		c.reply(fmt.Sprintf("229 Entering Extended Passive Mode (|||%d|)", port))
		return true
	case "LIST", "NLST", "MLSD":
		c.sendListing(cmd, arg)
		return true
	case "RETR":
		c.sendFile(arg)
		return true
	case "STOR", "APPE":
		c.recvFile(arg, cmd == "APPE")
		return true
	case "SIZE":
		target, _, err := c.resolve(arg)
		if err != nil {
			c.reply("550 取不到大小")
			return true
		}
		info, statErr := os.Stat(target)
		if statErr != nil || info.IsDir() {
			c.reply("550 取不到大小")
			return true
		}
		c.reply("213 " + strconv.FormatInt(info.Size(), 10))
		return true
	case "MDTM":
		target, _, err := c.resolve(arg)
		if err != nil {
			c.reply("550 取不到时间")
			return true
		}
		info, statErr := os.Stat(target)
		if statErr != nil {
			c.reply("550 取不到时间")
			return true
		}
		c.reply("213 " + info.ModTime().UTC().Format("20060102150405"))
		return true
	case "REST":
		n, err := strconv.ParseInt(strings.TrimSpace(arg), 10, 64)
		if err != nil || n < 0 {
			c.reply("501 不是个位置")
			return true
		}
		c.rest = n
		c.reply(fmt.Sprintf("350 从第 %d 字节接着传", n))
		return true
	case "DELE":
		if !c.s.writable() {
			c.reply("550 共享现在是只读的")
			return true
		}
		target, _, err := c.resolve(arg)
		if err == nil {
			err = os.Remove(target)
		}
		if err != nil {
			c.reply("550 删不掉")
			return true
		}
		c.reply("250 已删除")
		return true
	case "MKD", "XMKD":
		if !c.s.writable() {
			c.reply("550 共享现在是只读的")
			return true
		}
		target, vpath, err := c.resolve(arg)
		if err == nil {
			err = os.MkdirAll(target, 0o755)
		}
		if err != nil {
			c.reply("550 建不了目录")
			return true
		}
		c.reply(fmt.Sprintf(`257 "%s"`, vpath))
		return true
	case "RMD", "XRMD":
		if !c.s.writable() {
			c.reply("550 共享现在是只读的")
			return true
		}
		target, _, err := c.resolve(arg)
		if err == nil {
			err = os.Remove(target)
		}
		if err != nil {
			c.reply("550 删不掉这个目录（里面还有东西？）")
			return true
		}
		c.reply("250 已删除目录")
		return true
	case "RNFR":
		target, _, err := c.resolve(arg)
		if err != nil {
			c.reply("550 找不到要改名的东西")
			return true
		}
		c.rename = target
		c.reply("350 要改成什么名字？")
		return true
	case "RNTO":
		if !c.s.writable() {
			c.reply("550 共享现在是只读的")
			return true
		}
		target, _, err := c.resolve(arg)
		if c.rename == "" {
			c.reply("503 先说 RNFR")
			return true
		}
		if err == nil {
			err = os.Rename(c.rename, target)
		}
		c.rename = ""
		if err != nil {
			c.reply("550 改不了名")
			return true
		}
		c.reply("250 已改名")
		return true
	case "ABOR":
		c.closePasv()
		c.reply("226 中止")
		return true
	case "AUTH", "PBSZ", "PROT":
		c.reply("502 这里不走加密，局域网内直连")
		return true
	}
	c.reply("502 这条命令还不支持")
	return true
}

// openPasv 开一个临时数据端口，等客户端连过来。
func (c *ftpConn) openPasv() (int, error) {
	c.closePasv()
	ln, err := net.Listen("tcp4", fmt.Sprintf("%s:0", lanShareBindHost))
	if err != nil {
		return 0, err
	}
	c.pasv = ln
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func (c *ftpConn) closePasv() {
	if c.pasv != nil {
		_ = c.pasv.Close()
		c.pasv = nil
	}
}

// acceptData 等客户端把数据连接连上来；15 秒不来就算超时。
func (c *ftpConn) acceptData() (net.Conn, error) {
	if c.pasv == nil {
		return nil, errors.New("还没进入被动模式")
	}
	if tl, ok := c.pasv.(*net.TCPListener); ok {
		_ = tl.SetDeadline(time.Now().Add(15 * time.Second))
	}
	conn, err := c.pasv.Accept()
	c.closePasv()
	return conn, err
}

// virtual 把客户端给的路径补成绝对虚拟路径（以 / 开头）。
func (c *ftpConn) virtual(arg string, dirOnly bool) string {
	name := strings.TrimSpace(arg)
	if name == "" {
		return c.cwd
	}
	if strings.HasPrefix(name, "/") {
		return path.Clean(name)
	}
	return path.Clean(path.Join(c.cwd, name))
}

// resolve 把虚拟路径落到磁盘上，顺手挡住 ../ 想跳出去的手。
func (c *ftpConn) resolve(arg string) (string, string, error) {
	vpath := c.virtual(arg, false)
	root := c.s.rootNow()
	if root == "" {
		return "", vpath, errors.New("共享没开")
	}
	rel := strings.TrimPrefix(vpath, "/")
	target := filepath.Join(root, filepath.FromSlash(rel))
	check, err := filepath.Rel(root, target)
	if err != nil || check == ".." || strings.HasPrefix(check, ".."+string(filepath.Separator)) {
		return "", vpath, errors.New("跑到共享目录外面去了")
	}
	return target, vpath, nil
}

// sendListing 列目录：LIST 走 ls 那种格式，NLST 只给名字，MLSD 给机器读的。
func (c *ftpConn) sendListing(cmd, arg string) {
	target, _, err := c.resolve(arg)
	if err != nil {
		c.reply("550 找不到这个目录")
		return
	}
	entries, readErr := os.ReadDir(target)
	if readErr != nil {
		c.reply("550 读不了这个目录")
		return
	}
	c.reply("150 开始列目录")
	data, dataErr := c.acceptData()
	if dataErr != nil {
		c.reply("425 数据连接没连上")
		return
	}
	bw := bufio.NewWriter(data)
	for _, entry := range entries {
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		switch cmd {
		case "NLST":
			_, _ = bw.WriteString(entry.Name() + "\r\n")
		case "MLSD":
			kind := "file"
			if info.IsDir() {
				kind = "dir"
			}
			_, _ = fmt.Fprintf(bw, "type=%s;size=%d;modify=%s; %s\r\n",
				kind, info.Size(), info.ModTime().UTC().Format("20060102150405"), entry.Name())
		default:
			_, _ = bw.WriteString(ftpListLine(info) + "\r\n")
		}
	}
	_ = bw.Flush()
	_ = data.Close()
	c.reply("226 列完了")
}

// ftpListLine 是 ls -l 那一行的样子，手机文件管理器都认。
func ftpListLine(info os.FileInfo) string {
	mode := "-rw-r--r--"
	size := info.Size()
	if info.IsDir() {
		mode = "drwxr-xr-x"
		size = 0
	}
	return fmt.Sprintf("%s 1 owner group %12d %s %s", mode, size, info.ModTime().Format("Jan _2 15:04"), info.Name())
}

// sendFile 把电脑上的文件流给手机，下载进度也算进互传那张卡。
func (c *ftpConn) sendFile(arg string) {
	target, vpath, err := c.resolve(arg)
	if err != nil {
		c.reply("550 没有这个文件")
		return
	}
	file, openErr := os.Open(target)
	if openErr != nil {
		c.reply("550 打不开这个文件")
		return
	}
	defer file.Close()
	info, statErr := file.Stat()
	if statErr != nil || info.IsDir() {
		c.reply("550 这是个目录")
		return
	}
	if c.rest > 0 {
		if _, seekErr := file.Seek(c.rest, io.SeekStart); seekErr != nil {
			c.reply("550 接不上上次的位置")
			return
		}
	}
	c.reply("150 开始传")
	data, dataErr := c.acceptData()
	if dataErr != nil {
		c.reply("425 数据连接没连上")
		return
	}
	defer data.Close()
	var reader io.Reader = file
	if c.s.store != nil {
		c.s.store.beginPeerTransfer("down", "FTP · "+c.ip, path.Base(vpath), info.Size()-c.rest)
		reader = &shareCountingReader{r: file, store: c.s.store}
	}
	c.rest = 0
	_, copyErr := io.Copy(data, reader)
	if c.s.store != nil {
		c.s.store.endTransfer()
	}
	if copyErr != nil {
		c.reply("426 传到一半断了")
		return
	}
	c.reply("226 传完了")
}

// recvFile 收手机传上来的文件：先写 .part，写完再改名，半截文件不会进清单。
func (c *ftpConn) recvFile(arg string, appendMode bool) {
	if !c.s.writable() {
		c.reply("550 共享现在是只读的")
		return
	}
	target, vpath, err := c.resolve(arg)
	if err != nil {
		c.reply("550 路径不对")
		return
	}
	if mkErr := os.MkdirAll(filepath.Dir(target), 0o755); mkErr != nil {
		c.reply("550 建不了上级目录")
		return
	}
	c.reply("150 开始收")
	data, dataErr := c.acceptData()
	if dataErr != nil {
		c.reply("425 数据连接没连上")
		return
	}
	defer data.Close()
	flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	temp := target
	if !appendMode {
		temp = target + ".part"
		if c.rest > 0 {
			flags = os.O_CREATE | os.O_WRONLY
		}
	}
	out, createErr := os.OpenFile(temp, flags, 0o644)
	if createErr != nil {
		c.reply("550 写不了文件")
		return
	}
	if c.rest > 0 {
		if _, seekErr := out.Seek(c.rest, io.SeekStart); seekErr != nil {
			_ = out.Close()
			c.reply("550 接不上上次的位置")
			return
		}
	}
	c.rest = 0
	var reader io.Reader = data
	if c.s.store != nil {
		c.s.store.beginPeerTransfer("share", "FTP · "+c.ip, path.Base(vpath), 0)
		reader = &shareCountingReader{r: data, store: c.s.store}
	}
	written, copyErr := io.Copy(out, reader)
	if c.s.store != nil {
		c.s.store.endTransfer()
	}
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(temp)
		c.reply("426 传到一半断了")
		return
	}
	if temp != target {
		if renameErr := os.Rename(temp, target); renameErr != nil {
			_ = os.Remove(temp)
			c.reply("550 保存失败")
			return
		}
	}
	// FTP 协议里没有 UA，但同一台手机走过网页/WebDAV 时留下过机型，这里直接借用。
	from := "FTP"
	if model := deviceAliasForIP(c.ip); model != "" {
		from = model
	}
	if c.ip != "" {
		from += " · " + c.ip
	}
	c.s.noteUpload(target, written, from)
	c.reply("226 收完了")
}
