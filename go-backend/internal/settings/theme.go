package settings

import (
	"maps"
	"regexp"
	"strings"
	"time"

	"usage-monitor/internal/fsatomic"
	"usage-monitor/internal/jsonx"
)

var ThemeVars = strings.Fields("--background --card --foreground --muted-foreground --border --card-border --primary --primary-foreground --secondary --secondary-foreground --muted --accent --accent-foreground --destructive --error --ring --font-sans --font-mono --font-family --editor-font-family")
var unsafeCSS = regexp.MustCompile(`(?i)[\r\n;{}<>\\]|url\s*\(|expression\s*\(|@import`)

func NormalizeTheme(v jsonx.Object) jsonx.Object {
	color:=choose(lower(v["colorScheme"]),"","dark light")
	source:=choose(lower(v["source"]),"","cdp preload")
	raw:=jsonx.Obj(v["vars"])
	values:=jsonx.Object{}
	for _,k:=range ThemeVars {
		s:=strings.TrimSpace(jsonx.Str(raw[k]))
		if s!="" && len(s)<=220 && !unsafeCSS.MatchString(s) {values[k]=s}
	}
	if color=="" && values["--background"]==nil && values["--card"]==nil && values["--foreground"]==nil && values["--primary"]==nil && values["--border"]==nil {return nil}
	return jsonx.Object{"colorScheme":color,"vars":values,"source":source,"updatedAtMs":max(0,jsonx.Int(v["updatedAtMs"]))}
}

func ReadTheme(path string) jsonx.Object {
	var disk jsonx.Object
	_ = fsatomic.ReadJSON(path,&disk)
	return NormalizeTheme(disk)
}

func SaveTheme(path string,raw jsonx.Object,source string) (jsonx.Object,error) {
	candidate:=maps.Clone(raw)
	if candidate==nil {return nil,nil}
	candidate["source"]=source
	if jsonx.Int(candidate["updatedAtMs"])<=0 {candidate["updatedAtMs"]=time.Now().UnixMilli()}
	next:=NormalizeTheme(candidate)
	if next==nil {return nil,nil}
	old:=ReadTheme(path)
	if old["colorScheme"]==next["colorScheme"] && maps.Equal(jsonx.Obj(old["vars"]),jsonx.Obj(next["vars"])) {return old,nil}
	return next,fsatomic.WriteJSON(path,next)
}

func ThemeCSS(theme jsonx.Object) string {
	vars:=jsonx.Obj(theme["vars"])
	if len(vars)==0 {return ""}
	d:=make([]string,0,len(vars)+3)
	if s:=jsonx.Str(theme["colorScheme"]); s!="" {d=append(d,"color-scheme:"+s)}
	for _,k:=range ThemeVars {
		if x:=jsonx.Str(vars[k]);x!="" {
			d=append(d,k+":"+x)
			if k=="--font-sans" || k=="--font-mono" {d=append(d,"--host"+k[1:]+":"+x)}
		}
	}
	return ":root{"+strings.Join(d,";")+"}"
}
