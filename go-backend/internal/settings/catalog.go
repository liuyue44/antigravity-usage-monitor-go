package settings

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"usage-monitor/internal/fsatomic"
	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/paths"
)

const Repo = "yuhuan-dev/antigravity-usage-monitor"
const CloudURL = "https://raw.githubusercontent.com/"+Repo+"/main/pricing-catalog.json"
const releaseURL = "https://github.com/"+Repo+"/releases/latest"
const downloadURL = releaseURL+"/download/usage-monitor.zip"

type Rates struct { Input, Cache, Output, ImageOutput float64 }
type Phase struct { From, Until int64; Rates }
type Price struct {
	Rates
	Short, Family string
	Phases []Phase
}
type Catalog struct {
	Prices map[string]Price
	Aliases map[string]string
	Status jsonx.Object
}

func (p Price) At(ms int64) Rates {
	if ms>0 {
		for _,f:=range p.Phases {
			if ms>=f.From && (f.Until==0 || ms<f.Until) {return f.Rates}
		}
	}
	return p.Rates
}

func ReadCatalog(p paths.Paths) *Catalog {
	v:=p.Version()
	c:=&Catalog{Prices:make(map[string]Price),Aliases:make(map[string]string),Status:jsonx.Object{
		"currentPluginVersion":v,"latestPluginVersion":v,"updateAvailable":false,"installMode":"release",
		"releaseUrl":releaseURL,"downloadUrl":downloadURL,"catalogVersion":"builtin","catalogUpdatedAt":nil,
		"lastSyncedAtMs":0,"source":"builtin","isSyncing":false,"lastSyncError":nil,"isUpdating":false,"lastUpdateResult":nil,"lastUpdateError":nil,
	}}
	for i,file:=range []string{filepath.Join(p.Plugin,"pricing-catalog.json"),p.File(RemotePricing)} {
		var raw jsonx.Object
		if fsatomic.ReadJSON(file,&raw)!=nil || jsonx.Int(raw["schemaVersion"])!=1 {continue}
		for k,value:=range jsonx.Obj(raw["pricing"]) {
			cfg:=jsonx.Obj(value)
			r,ok:=readRates(cfg,Rates{});if !ok {continue}
			price:=Price{Rates:r,Short:jsonx.Str(cfg["short"]),Family:jsonx.Str(cfg["family"])}
			for _,v:=range jsonx.Arr(cfg["phases"]) {
				x:=jsonx.Obj(v); ph,ok:=readRates(x,r);if !ok {continue}
				price.Phases=append(price.Phases,Phase{fromTo(x,"from"),fromTo(x,"until"),ph})
			}
			c.Prices[strings.ToLower(k)]=price
		}
		for k,value:=range jsonx.Obj(raw["placeholders"]) {
			id:=jsonx.First(value,jsonx.Obj(value)["modelId"],jsonx.Obj(value)["model"])
			if id!="" {c.Aliases[strings.ToLower(k)]=strings.ToLower(id)}
		}
		c.Status["source"]=[]string{"local","remote"}[i]
		c.Status["catalogVersion"],c.Status["catalogUpdatedAt"]=raw["catalogVersion"],raw["updatedAt"]
		c.Status["lastSyncedAtMs"]=jsonx.Int(raw["fetchedAtMs"])
		for _,key:=range []string{"releaseUrl","downloadUrl"} {
			if s:=trustedURL(jsonx.Str(raw[key])); s!="" {c.Status[key]=s}
		}
		if s:=jsonx.Str(raw["latestPluginVersion"]); compareVersion(s,v)>0 {c.Status["latestPluginVersion"]=s;c.Status["updateAvailable"]=true}
	}
	c.Status["modelCount"],c.Status["placeholderCount"]=len(c.Prices),len(c.Aliases)
	return c
}

func trustedURL(s string) string {
	u,err:=url.Parse(s)
	if err!=nil || u.Scheme!="https" || u.Host!="github.com" || !strings.HasPrefix(strings.ToLower(u.Path),"/"+Repo+"/") {return ""}
	return s
}

func compareVersion(a,b string) int {
	fr:=func(s string)([3]int,bool) {
		var a [3]int; x:=strings.Split(strings.SplitN(strings.TrimPrefix(s,"v"),"-",2)[0],".")
		if len(x)!=3{return a,false}
		for i,s:=range x { n,e:=strconv.Atoi(s);if e!=nil||n<0{return a,false};a[i]=n }
		return a,true
	}
	x,ok:=fr(a);if !ok{return -1};y,_:=fr(b)
	for i:=range x {if x[i]!=y[i]{return cmp.Compare(x[i],y[i])}}
	return 0
}

func readRates(v jsonx.Object, base Rates) (Rates,bool) {
	for i,k:=range []string{"input","cache","output","imageOutput"} {
		dst:=[]*float64{&base.Input,&base.Cache,&base.Output,&base.ImageOutput}
		if n,ok:=jsonx.Number(v[k]);ok && n>=0 { *dst[i]=n }
	}
	return base,base.Input>0 && base.Output>0
}

func fromTo(x jsonx.Object,key string) int64 {
	if n:=jsonx.Int(x[key+"Ms"]);n>0{return n}
	return jsonx.Millis(x[key])
}

func SaveRemoteCatalog(path string, raw jsonx.Object, at int64) error {
	if jsonx.Int(raw["schemaVersion"])!=1 || len(jsonx.Obj(raw["pricing"]))==0 {
		return fmt.Errorf("invalid cloud catalog schema")
	}
	raw["sourceUrl"],raw["fetchedAtMs"]=CloudURL,at
	return fsatomic.WriteJSONIfChanged(path,raw)
}

var builtinFX = map[string]float64{"USD":1,"CNY":7.2,"TWD":32.5,"JPY":152,"KRW":1380,"EUR":.92,"GBP":.79,"HKD":7.8,
	"SGD":1.34,"MYR":4.45,"AUD":1.54,"CAD":1.39,"CHF":.88,"INR":84.5,"THB":34.5,"IDR":15800,"VND":25400,"PHP":58.5,"BRL":5.8,"MXN":20.2}

func FXStatus(path string) jsonx.Object {
	var disk jsonx.Object
	_ = fsatomic.ReadJSON(path,&disk)
	rates:=jsonx.Object{}
	for k,v:=range builtinFX {rates[k]=v}
	for k,v:=range jsonx.Obj(disk["rates"]) {if n:=jsonx.Num(v); n>0 && n<1e6 {rates[k]=n}}
	rates["USD"]=1
	return jsonx.Object{"source":jsonx.First(disk["source"],"builtin"),"date":disk["date"],"fetchedAtMs":jsonx.Int(disk["fetchedAtMs"]),"isSyncing":false,"lastError":nil,"rates":rates}
}

func CLIConfig(p paths.Paths) jsonx.Object {
	for _,product:=range []string{"antigravity-cli","antigravity"} {
		var x map[string]json.RawMessage
		if fsatomic.ReadJSON(filepath.Join(p.Gemini,product,"settings.json"),&x)!=nil {continue}
		var cfg jsonx.Object
		_ = json.Unmarshal(x["statusLine"],&cfg)
		cmd:=jsonx.Str(cfg["command"])
		if cmd==""{continue}
		managed:=strings.Contains(cmd,"cli-statusline.mjs") || strings.Contains(cmd,"usage-monitor") && strings.Contains(cmd,"statusline")
		var flags string
		if managed {if i:=strings.Index(cmd," --");i>=0 {flags=strings.TrimSpace(cmd[i:])}}
		return jsonx.Object{"installed":managed,"configured":true,"preservedCustom":!managed,"managedFlags":flags}
	}
	return jsonx.Object{"installed":false,"configured":false,"preservedCustom":false,"managedFlags":""}
}
