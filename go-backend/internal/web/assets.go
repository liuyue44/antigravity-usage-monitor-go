package web

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"usage-monitor/internal/settings"
)

type asset struct {
	data []byte
	mtime time.Time
	size int64
}

type Assets struct {
	mu sync.Mutex
	m map[string]asset
	html, htmlTheme string
	htmlMod time.Time
	theme asset
}

func (a *Assets) Read(path string) ([]byte,error) {
	f,err:=os.Stat(path)
	if err!=nil {return nil,err}
	a.mu.Lock();defer a.mu.Unlock()
	return a.load(path,f)
}

func (a *Assets) load(path string,f os.FileInfo) ([]byte,error) {
	if v,ok:=a.m[path];ok && v.mtime.Equal(f.ModTime()) && v.size==f.Size() {return v.data,nil}
	b,err:=os.ReadFile(path)
	if err!=nil {return nil,err}
	if a.m==nil {a.m=make(map[string]asset)}
	a.m[path]=asset{b,f.ModTime(),f.Size()}
	return b,nil
}

var stylesheet=regexp.MustCompile(`(?i)[ \t]*<link\s+rel="stylesheet"`)
var headEnd=regexp.MustCompile(`(?i)</head>`)

func (a *Assets) Index(panel,themePath string) (string,error) {
	file:=filepath.Join(panel,"index.html")
	f,err:=os.Stat(file);if err!=nil {return "",err}
	a.mu.Lock();defer a.mu.Unlock()
	old:=a.m[file]
	b,err:=a.load(file,f);if err!=nil {return "",err}
	css:=string(a.theme.data)
	if st,e:=os.Stat(themePath);e!=nil {
		a.theme=asset{};css=""
	} else if !st.ModTime().Equal(a.theme.mtime) || st.Size()!=a.theme.size {
		css=settings.ThemeCSS(settings.ReadTheme(themePath))
		a.theme=asset{[]byte(css),st.ModTime(),st.Size()}
	}
	if a.html!="" && old.mtime.Equal(f.ModTime()) && old.size==f.Size() && a.htmlMod.Equal(f.ModTime()) && css==a.htmlTheme {return a.html,nil}
	a.html,a.htmlTheme,a.htmlMod=injectTheme(string(b),css),css,f.ModTime()
	return a.html,nil
}

func injectTheme(html,css string) string {
	if css=="" {return html}
	p:=stylesheet.FindStringIndex(html)
	if p==nil {p=headEnd.FindStringIndex(html)}
	if p==nil {return html}
	return html[:p[0]]+`  <style id="ag-host-theme-fallback">`+css+"</style>\n"+html[p[0]:]
}

const preloadFallback = `(() => {
  const q = new URLSearchParams(location.search);
  const token = q.get('token') || '';
  const conversationId = q.get('conversationId') || '';
  const send = (url, options = {}) => {
    const target = new URL(url, location.href);
    if (target.origin !== location.origin) return Promise.reject(new Error('Invalid sidecar URL'));
    const headers = new Headers(options.headers);
    headers.set('Content-Type', 'application/json');
    if (token) headers.set('X-Sidecar-Token', token);
    return fetch(target, { ...options, headers });
  };
  const agent = async (action, body) => {
    const res = await send('/_sidecar/' + action, { method: 'POST', body: JSON.stringify(body) });
    if (!res.ok) throw new Error('Sidecar request failed: ' + res.status);
    return res.json();
  };
  window.sidecar = window.sidecar || {
    fetch: send, conversationId,
    agent: {
      sendMessage: (message, id = conversationId) => agent('send-message', { message, conversationId: id }),
      startConversation: (message, title) => agent('new-conversation', { message, title }),
      getConversationMetadata: (id) => agent('get-conversation-metadata', { conversationId: id })
    }
  };
})();`

func localize(html,lang string) string {
	titles:=map[string]string{
		"zh-CN":"Antigravity 用量监控","zh-TW":"Antigravity 用量監控","en-US":"Antigravity Usage Monitor","ja-JP":"Antigravity 使用量モニター",
		"ko-KR":"Antigravity 사용량 모니터","de-DE":"Antigravity Nutzungsmonitor","fr-FR":"Moniteur d’utilisation Antigravity",
		"vi-VN":"Giám sát Dung lượng &amp; Tốc độ",
	}
	html=strings.Replace(html,`<html lang="zh-CN">`,`<html lang="`+lang+`">`,1)
	if title:=titles[lang];title!="" {
		if from:=strings.Index(html,"<title>");from>=0 {if to:=strings.Index(html[from:],"</title>");to>=0 {html=html[:from+7]+title+html[from+to:]}}
	}
	return html
}
