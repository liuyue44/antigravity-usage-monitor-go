// Package export handles native file export and explicit cloud/FX refreshes.
package export

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"usage-monitor/internal/fsatomic"
	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/paths"
	"usage-monitor/internal/settings"
)

const MaxBytes=8<<20

var allowed=[]string{".json",".csv",".md",".txt",".xlsx"}
var forbiddenFilename=regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]`)
var reservedWindows=regexp.MustCompile(`(?i)^(CON|PRN|AUX|NUL|COM[1-9]|LPT[1-9])(\.|$)`)

type Files struct {
	Paths paths.Paths
	mu sync.Mutex
	recent []string
}

func fail(status int,msg string) (int,jsonx.Object) {
	return status,jsonx.Object{"ok":false,"status":status,"error":msg}
}

func (f *Files) Save(v jsonx.Object) (int,jsonx.Object) {
	content,ok:=v["content"].(string)
	if !ok {return fail(400,"Export content must be a string")}
	name:=strings.Trim(forbiddenFilename.ReplaceAllString(strings.TrimSpace(jsonx.Str(v["filename"])),"_"),". ")
	ext:=strings.ToLower(filepath.Ext(name))
	base:=strings.TrimRight(strings.TrimSuffix(name,filepath.Ext(name)),". ")
	if !slices.Contains(allowed,ext) {
		ext=map[string]string{"application/json":".json","text/csv":".csv","text/markdown":".md","application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":".xlsx"}[strings.SplitN(jsonx.Str(v["mimeType"]),";",2)[0]]
		if ext=="" {ext=".txt"}
	}
	if base=="" || reservedWindows.MatchString(base) {base="usage-monitor-export"}
	if r:=[]rune(base);len(r)>100 {base=string(r[:100])}
	var payload []byte
	if v["encoding"]=="base64" {
		raw:=strings.Join(strings.Fields(content),"")
		if len(raw)>base64.StdEncoding.EncodedLen(MaxBytes) {return fail(413,"Export file exceeds 8 MB")}
		var err error
		payload,err=base64.StdEncoding.DecodeString(raw)
		if err!=nil {return fail(400,"Invalid base64 export payload")}
	} else {payload=[]byte(content)}
	if len(payload)>MaxBytes {return fail(413,"Export file exceeds 8 MB")}
	dir,src:=filepath.Join(f.Paths.Home,"Downloads"),"downloads"
	if st,err:=os.Stat(dir);err!=nil || !st.IsDir() || f.Paths.Home=="" {
		dir,src=f.Paths.File("exports"),"data_exports"
		if err:=os.MkdirAll(dir,0700);err!=nil {return fail(500,err.Error())}
	}
	dir,err:=filepath.Abs(dir);if err!=nil {return fail(500,err.Error())}
	for i:=0;i<=1000;i++ {
		filename:=base+ext
		if i>0 {filename=fmt.Sprintf("%s (%d)%s",base,i,ext)}
		target:=filepath.Join(dir,filename)
		file,err:=os.OpenFile(target,os.O_WRONLY|os.O_CREATE|os.O_EXCL,0600)
		if errors.Is(err,os.ErrExist) {continue}
		if err!=nil {return fail(500,err.Error())}
		_,err=file.Write(payload)
		if err=errors.Join(err,file.Close());err!=nil {_ = os.Remove(target);return fail(500,err.Error())}
		f.mu.Lock()
		f.recent=append(f.recent,target)
		if len(f.recent)>64 {f.recent=f.recent[len(f.recent)-64:]}
		f.mu.Unlock()
		return 200,jsonx.Object{"ok":true,"status":200,"filePath":target,"dirPath":dir,"fileName":filename,"bytes":len(payload),"source":src}
	}
	return fail(500,"Could not allocate an export filename")
}

func (f *Files) Reveal(v jsonx.Object) (int,jsonx.Object) {
	raw:=strings.TrimSpace(jsonx.Str(v["filePath"]))
	if raw=="" || strings.ContainsAny(raw,"\r\n\"\x00") {return fail(400,"Invalid file path")}
	p,err:=filepath.Abs(raw);if err!=nil {return fail(400,"Invalid file path")}
	f.mu.Lock();ok:=slices.Contains(f.recent,p);f.mu.Unlock()
	if !ok {return fail(403,"Path is not an authorized export file")}
	if st,err:=os.Lstat(p);err!=nil || !st.Mode().IsRegular() {return fail(404,"Exported file no longer exists")}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":cmd=exec.Command("explorer.exe","/select,"+p)
	case "darwin":cmd=exec.Command("open","-R",p)
	default:cmd=exec.Command("xdg-open",filepath.Dir(p))
	}
	if err:=cmd.Start();err!=nil {return fail(500,err.Error())}
	go func(){_ = cmd.Wait()}()
	return 200,jsonx.Object{"ok":true,"status":200,"filePath":p}
}

var providerClient=&http.Client{Timeout:6*time.Second,
	CheckRedirect:func(*http.Request,[]*http.Request)error{return http.ErrUseLastResponse}}

func fetch(ctx context.Context,source string,limit int64) (jsonx.Object,error) {
	req,err:=http.NewRequestWithContext(ctx,http.MethodGet,source,nil);if err!=nil{return nil,err}
	req.Header.Set("Accept","application/json");req.Header.Set("Cache-Control","no-cache")
	res,err:=providerClient.Do(req);if err!=nil{return nil,err};defer res.Body.Close()
	if res.StatusCode!=200 {return nil,fmt.Errorf("HTTP %d",res.StatusCode)}
	var raw jsonx.Object
	err=json.NewDecoder(io.LimitReader(res.Body,limit)).Decode(&raw)
	return raw,err
}

func Cloud(ctx context.Context,p paths.Paths) (jsonx.Object,error) {
	raw,err:=fetch(ctx,settings.CloudURL,4<<20)
	if err==nil {err=settings.SaveRemoteCatalog(p.File(settings.RemotePricing),raw,time.Now().UnixMilli())}
	out:=settings.ReadCatalog(p).Status
	if err!=nil {out["lastSyncError"]=err.Error()}
	return out,err
}

func FX(ctx context.Context,p paths.Paths) (jsonx.Object,error) {
	const primary="https://api.frankfurter.dev/v1/latest?base=USD"
	const fallback="https://open.er-api.com/v6/latest/USD"
	source:="frankfurter"
	raw,err:=fetch(ctx,primary,256<<10)
	if err==nil && len(jsonx.Obj(raw["rates"]))==0 {err=errors.New("empty exchange rate table")}
	if err!=nil {
		source="er-api";raw,err=fetch(ctx,fallback,256<<10)
	}
	if err==nil {
		rates:=jsonx.Object{"USD":1}
		for k,v:=range jsonx.Obj(raw["rates"]) {if n:=jsonx.Num(v);len(k)==3 && n>0 && n<1e6 {rates[k]=n}}
		if len(rates)<=1 {err=errors.New("empty exchange rate table")} else {
			date:=jsonx.Str(raw["date"])
			if date=="" {
				if ts:=jsonx.Int(raw["time_last_update_unix"]);ts>0 {date=time.Unix(ts,0).UTC().Format(time.DateOnly)}
			}
			err=fsatomic.WriteJSONIfChanged(p.File(settings.FX),jsonx.Object{"source":source,"date":date,"fetchedAtMs":time.Now().UnixMilli(),"rates":rates})
		}
	}
	out:=settings.FXStatus(p.File(settings.FX))
	if err!=nil {out["lastError"]=err.Error()}
	return out,err
}
