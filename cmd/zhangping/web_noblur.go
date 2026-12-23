package main

import (
	"context"
	"time"

	"github.com/egoist/mygo"
)

// webNoBlurScript 关掉网页自己的毛玻璃。
//
// 站点（新浪搜索这种）的吸顶条爱用 backdrop-filter: blur()，让条子把身后的
// 内容糊一层。WebView2 里这层模糊是每帧按身后内容重算的：页面一动、鼠标在
// 上面划一下，模糊层就重算一遍，压在别的窗口（Edge、资源管理器）上面时这条
// 带子会一亮一暗地闪。条子本身还是半透明，但只是固定一层灰，不会跳。
//
// 只动 backdrop-filter，不改站点配色；页面自己用 <canvas>/<video> 画的背景
// 全都不受影响。
const webNoBlurScript = `(function(){
  try {
    if (!document.documentElement) return "no-root";
    var id = "zhangping-no-blur";
    var old = document.getElementById(id);
    if (old) old.remove();
    var s = document.createElement("style");
    s.id = id;
    s.textContent = "*,*::before,*::after{backdrop-filter:none !important;-webkit-backdrop-filter:none !important;filter:progid:DXImageTransform.Microsoft.Blur(pixelradius=0) !important}";
    document.documentElement.appendChild(s);
    return "ok";
  } catch (e) {
    return "err:" + e;
  }
})()`

// injectWebNoBlur 在页面加载完成后把毛玻璃关掉。站点是动态渲染的，样式表
// 后插也会覆盖先到的元素，所以只要挂一个 !important 的 style 就够。
func (a *app) injectWebNoBlur(view *mygo.WebView) {
	if view == nil || view.IsDestroyed() {
		return
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		if view.IsDestroyed() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		res, err := view.Page().EvalContext(ctx, webNoBlurScript)
		if err != nil {
			logWebPlay("关毛玻璃失败：%v", err)
			return
		}
		logWebPlay("关毛玻璃：%v", res)
	}()
}