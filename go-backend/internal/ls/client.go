// Package ls discovers Antigravity hubs and calls the LanguageServerService Connect API.
package ls

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"usage-monitor/internal/fsatomic"
	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/lease"
	"usage-monitor/internal/proc"
)

const service = "/exa.language_server_pb.LanguageServerService/"

var ErrOffline = errors.New("Antigravity Language Server is unavailable")

type endpoint struct { base,csrf string; pid int }

type Client struct {
	static endpoint
	dirs []string
	remote bool
	normal, loopback *http.Client
	mu sync.Mutex
	state endpoint
	next time.Time
	fallback func(context.Context,string,jsonx.Object)(jsonx.Object,error)
}

func New(addr,csrf string,dirs []string) *Client {
	addr=strings.TrimRight(strings.TrimSpace(addr),"/")
	if addr!="" && addr!="test.invalid" && !strings.Contains(addr,"://") {addr="http://"+addr}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy=nil; tr.MaxIdleConnsPerHost=2
	selfSigned:=tr.Clone()
	selfSigned.TLSClientConfig=&tls.Config{MinVersion:tls.VersionTLS12,InsecureSkipVerify:true} // loopback only
	noRedirect:=func(*http.Request,[]*http.Request)error{return http.ErrUseLastResponse}
	return &Client{static:endpoint{base:addr,csrf:csrf},dirs:dirs,
		normal:&http.Client{Transport:tr,Timeout:6*time.Second,CheckRedirect:noRedirect},
		loopback:&http.Client{Transport:selfSigned,Timeout:6*time.Second,CheckRedirect:noRedirect}}
}

func (c *Client) Invalidate() {
	c.mu.Lock(); c.state,c.next=endpoint{},time.Time{}; c.mu.Unlock()
}

func (c *Client) SetFallback(f func(context.Context,string,jsonx.Object)(jsonx.Object,error)) {
	c.mu.Lock(); c.fallback=f; c.mu.Unlock()
}

func NewRemote(rpc func(context.Context,string,jsonx.Object)(jsonx.Object,error)) *Client {
	return &Client{remote:true,fallback:rpc}
}

func (c *Client) Address() string {
	c.mu.Lock(); defer c.mu.Unlock()
	return jsonx.First(c.static.base,c.state.base)
}

func (c *Client) Call(ctx context.Context, method string, body jsonx.Object) (jsonx.Object,error) {
	if c.remote {return c.fallback(ctx,method,body)}
	if c.static.base=="test.invalid" {return nil,ErrOffline}
	e:=c.resolve(ctx)
	if e.base!="" {
		out,err:=c.post(ctx,e,method,body)
		if err==nil {return out,nil}
		if c.static.base=="" && ctx.Err()==nil {
			// A restarted hub should be rediscovered on the next request.
			c.mu.Lock()
			if c.state==e && time.Now().After(c.next) {c.state=endpoint{}}
			c.mu.Unlock()
		}
		c.mu.Lock(); f:=c.fallback; c.mu.Unlock()
		if f!=nil && ctx.Err()==nil {if v,e:=f(ctx,method,body);e==nil {return v,nil}}
		return nil,err
	}
	c.mu.Lock(); f:=c.fallback; c.mu.Unlock()
	if f!=nil && ctx.Err()==nil {return f(ctx,method,body)}
	return nil,ErrOffline
}

func (c *Client) post(ctx context.Context,e endpoint,method string,body jsonx.Object) (jsonx.Object,error) {
	if body==nil {body=jsonx.Object{}}
	b,err:=json.Marshal(body); if err!=nil {return nil,err}
	req,err:=http.NewRequestWithContext(ctx,http.MethodPost,e.base+service+method,bytes.NewReader(b))
	if err!=nil {return nil,err}
	req.Header.Set("Content-Type","application/json")
	req.Header.Set("Connect-Protocol-Version","1")
	req.Header.Set("X-Codeium-CSRF-Token",e.csrf)
	hc:=c.normal
	if req.URL.Scheme=="https" && isLoopback(req.URL) {hc=c.loopback}
	res,err:=hc.Do(req);if err!=nil {return nil,err};defer res.Body.Close()
	if res.StatusCode<200 || res.StatusCode>=300 {return nil,fmt.Errorf("%s: HTTP %d",method,res.StatusCode)}
	var out jsonx.Object
	err=json.NewDecoder(io.LimitReader(res.Body,24<<20)).Decode(&out)
	return out,err
}

func isLoopback(u *url.URL) bool {
	h:=u.Hostname()
	return strings.EqualFold(h,"localhost") || net.ParseIP(h).IsLoopback()
}

type candidate struct { e endpoint; mtime int64; priority int }
func sortCandidates(c []candidate) {
	slices.SortStableFunc(c,func(a,b candidate)int{
		if b.priority!=a.priority {return b.priority-a.priority}
		if a.mtime>b.mtime {return -1}; if a.mtime<b.mtime {return 1}
		return b.e.pid-a.e.pid
	})
}

func options(port int,csrf string,pid int,httpsFirst bool) []endpoint {
	if port<1 || port>65535 {return nil}
	addr:="://127.0.0.1:"+strconv.Itoa(port)
	out:=[]endpoint{{"http"+addr,csrf,pid},{"https"+addr,csrf,pid}}
	if httpsFirst {out[0],out[1]=out[1],out[0]}
	return out
}

func (c *Client) resolve(ctx context.Context) endpoint {
	if c.static.base!="" {return c.static}
	c.mu.Lock(); defer c.mu.Unlock()
	if c.state.base!="" && (c.state.pid<=0 || lease.PIDAlive(c.state.pid)) {return c.state}
	c.state=endpoint{}
	if time.Now().Before(c.next) || ctx.Err()!=nil {return c.state}
	c.next=time.Now().Add(25*time.Second)
	ctx,cancel:=context.WithTimeout(ctx,4*time.Second); defer cancel()
	parents:=make(map[int]bool)
	for _,p:=range proc.Ancestors(ctx) {parents[p.PID]=true}
	seen:=make(map[endpoint]bool)
	probe:=func(all []candidate)endpoint{
		sortCandidates(all)
		for _,x:=range all {
			e:=x.e
			if seen[e] || ctx.Err()!=nil {continue}; seen[e]=true
			pctx,stop:=context.WithTimeout(ctx,650*time.Millisecond)
			_,err:=c.post(pctx,e,"GetUserStatus",nil)
			stop()
			if err==nil {return e}
		}
		return endpoint{}
	}
	var all []candidate
	for _,dir:=range c.dirs {
		list,_:=os.ReadDir(dir)
		for _,f:=range list {
			name:=strings.ToLower(f.Name())
			if f.IsDir() || !strings.HasPrefix(name,"hub_") || !strings.HasSuffix(name,".json") {continue}
			var v jsonx.Object
			if fsatomic.ReadJSON(filepath.Join(dir,f.Name()),&v)!=nil {continue}
			pid:=int(jsonx.Int(v["pid"]))
			token:=jsonx.First(v["csrfToken"],v["csrf_token"])
			if token=="" || pid>0 && !lease.PIDAlive(pid) {continue}
			st,err:=f.Info();if err!=nil {continue}
			priority:=95;if parents[pid] {priority=115}
			hp:=int(jsonx.Int(v["httpPort"]));if hp==0 {hp=int(jsonx.Int(v["port"]))}
			for _,e:=range append(options(hp,token,pid,false),options(int(jsonx.Int(v["httpsPort"])),token,pid,true)...) {
				all=append(all,candidate{e,st.ModTime().UnixMilli(),priority})
			}
		}
	}
	if e:=probe(all);e.base!="" {c.state=e;return e}
	all=all[:0]
	for _,p:=range proc.List(ctx) {
		if ctx.Err()!=nil {break}
		m:=csrfArg.FindStringSubmatch(p.Command); if len(m)==0 {continue}
		token:=strings.Trim(m[2],"'"+`"`)
		if token=="" {continue}
		priority:=65;if parents[p.PID] {priority=100}
		ports:=portArg.FindAllStringSubmatch(p.Command,-1)
		if len(ports)>0 {
			for _,m:=range ports {
				port,_:=strconv.Atoi(m[3])
				for _,e:=range options(port,token,p.PID,strings.Contains(m[1],"https")) {all=append(all,candidate{e,0,priority})}
			}
		} else {
			for _,port:=range proc.Listening(ctx,p.PID) {
				for _,e:=range options(port,token,p.PID,false) {all=append(all,candidate{e,0,priority})}
			}
		}
	}
	c.state=probe(all)
	return c.state
}

var csrfArg=regexp.MustCompile(`(?i)--csrf[-_]token(=|\s+)("[^"]+"|'[^']+'|[^\s"']+)`)
var portArg=regexp.MustCompile(`(?i)--(hub[-_]port|http[-_]port|https[-_]server[-_]port|server[-_]port)(=|\s+)["']?([0-9]{1,5})\b`)
