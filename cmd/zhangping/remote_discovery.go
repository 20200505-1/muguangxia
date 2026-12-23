package main

import (
	"encoding/json"
	"net"
	"os"
	"strings"
	"time"
)

// remoteDiscoveryPort 是手机广播找电脑的端口，和遥控的 HTTP 端口分开：
// HTTP 端口会往后试（17890 起），手机不知道最后落在哪个，所以固定一个。
const remoteDiscoveryPort = 17899

// remoteDiscoveryRequest 是手机喊的那一句，尽量短：一次广播要发给全网段。
const remoteDiscoveryRequest = "ZP_DISCOVER 1"

// remoteDiscoveryReply 是电脑回的设备信息。手机拿这条就能直接连，
// 不用再扫码：同网段的明文广播，和二维码里的 URL 是同一个暴露面。
type remoteDiscoveryReply struct {
	App   string `json:"app"`   // 固定 "zhangping"
	Proto int    `json:"proto"` // 协议版本
	Name  string `json:"name"`  // 电脑名，列表里显示成「DESKTOP-xxx 的幕光匣」
	Port  int    `json:"port"`  // 遥控 HTTP 端口
	Token string `json:"token"` // 配对码，和二维码里 ?t= 的一致
}

// remoteDiscovery 是本机的发现应答器：收到广播就回一句，其他包一律不理。
type remoteDiscovery struct {
	conn *net.UDPConn
	srv  *remoteServer
}

// startDiscovery 把发现端口挂起来；端口被别的程序占住就安静地放弃，
// 遥控本身照常能用（手机还能扫码）。
func (s *remoteServer) startDiscovery() {
	s.mu.Lock()
	if s.disc != nil {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: remoteDiscoveryPort})
	if err != nil {
		return
	}
	d := &remoteDiscovery{conn: conn, srv: s}

	s.mu.Lock()
	s.disc = d
	s.mu.Unlock()

	go d.serve()
}

// stopDiscovery 关掉应答器，留着会一直占端口。
func (s *remoteServer) stopDiscovery() {
	s.mu.Lock()
	d := s.disc
	s.disc = nil
	s.mu.Unlock()
	if d != nil {
		_ = d.conn.Close()
	}
}

func (d *remoteDiscovery) serve() {
	buf := make([]byte, 256)
	for {
		_ = d.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, from, err := d.conn.ReadFromUDP(buf)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				if d.closed() {
					return
				}
				continue
			}
			return
		}
		if !strings.HasPrefix(string(buf[:n]), "ZP_DISCOVER") {
			continue
		}
		reply, ok := d.srv.discoveryReply()
		if !ok {
			continue
		}
		if _, err := d.conn.WriteToUDP(reply, from); err != nil {
			return
		}
	}
}

func (d *remoteDiscovery) closed() bool {
	d.srv.mu.Lock()
	defer d.srv.mu.Unlock()
	return d.srv.disc != d
}

// discoveryReply 组装一句应答：服务没开、没有配对码就不回。
func (s *remoteServer) discoveryReply() ([]byte, bool) {
	s.mu.Lock()
	port, token, running := s.port, s.token, s.running
	s.mu.Unlock()
	if !running || port == 0 || token == "" {
		return nil, false
	}
	name := remoteDeviceName()
	payload, err := json.Marshal(remoteDiscoveryReply{
		App:   "zhangping",
		Proto: 1,
		Name:  name,
		Port:  port,
		Token: token,
	})
	if err != nil {
		return nil, false
	}
	return payload, true
}

// remoteDeviceName 给手机列表用：拿不到电脑名就退回「这台电脑」。
func remoteDeviceName() string {
	name, err := os.Hostname()
	name = strings.TrimSpace(name)
	if err != nil || name == "" {
		return "这台电脑"
	}
	return name
}