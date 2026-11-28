package statusline

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/settings"
)

const (
	reset = "\x1b[0m"
	bold = "\x1b[1m"
	bright = "\x1b[38;2;226;232;240m"
	normal = "\x1b[38;2;203;213;225m"
	muted = "\x1b[38;2;148;163;184m"
	dim = "\x1b[38;2;120;133;155m"
	chrome = "\x1b[38;2;136;142;150m"
	sepColor = "\x1b[38;2;110;122;140m"
	idleDot = "\x1b[38;2;100;116;139m"
	blue = "\x1b[38;2;96;165;250m"
	good = "\x1b[38;2;52;211;153m"
	info = "\x1b[38;2;56;189;248m"
	warn = "\x1b[38;2;251;191;36m"
	danger = "\x1b[38;2;248;113;113m"
)

type languageCopy struct{ctx,gen,idle,avg,sum,cache,quota,empty,week,active,sub string}
var copies=map[string]languageCopy{
	"en-US":{"Ctx","Gen...","Idle","avg ","sum ","cache ","5h","Quota --","w","active","sub"},
	"zh-CN":{"上下文","生成中...","空闲","均 ","总 ","缓存 ","余","余 --%","周","运行中","子"},
	"zh-TW":{"上下文","生成中...","閒置","均 ","總 ","快取 ","餘","餘 --%","週","執行中","子"},
	"ja-JP":{"Ctx","生成中...","待機","平均 ","計 ","キャッシュ ","残","残 --%","週","実行中","子"},
	"ko-KR":{"Ctx","생성중...","대기","평균 ","합 ","캐시 ","잔여","잔여 --%","주","실행","서브"},
	"de-DE":{"Ctx","Gen...","Leerlauf","Ø ","Σ ","Cache ","5h","Kontingent --","W","aktiv","Sub"},
	"fr-FR":{"Ctx","Gén...","Inactif","moy. ","tot. ","cache ","5h","Quota --","S","actif","sous"},
	"vi-VN":{"Ctx","Đang chạy...","Chờ","TB ","tổng ","cache ","5g","Quota --","T","chạy","sub"},
}

var ansi=regexp.MustCompile(`\x1b\[[0-9;]*m`)
var effortSuffix=regexp.MustCompile(`(?i)\s+\((low|medium|high|xhigh|extra[ -]high|max|thinking)\)\s*$`)

func clean(s string) string {return strings.TrimSpace(strings.Map(func(r rune)rune{if unicode.IsControl(r){return -1};return r},s))}

func runeWidth(r rune) int {
	if unicode.Is(unicode.Mn,r) || unicode.Is(unicode.Me,r) {return 0}
	if unicode.In(r,unicode.Han,unicode.Hiragana,unicode.Katakana,unicode.Hangul) || r>=0xff01 && r<=0xff60 || r>=0x1f300 && r<=0x1faff || r==0x3000 {return 2}
	return 1
}

func width(s string) int {n:=0;for _,r:=range ansi.ReplaceAllString(s,""){n+=runeWidth(r)};return n}

func tint(s,color string,on bool) string {if on && s!=""{return color+s+reset};return s}

func shade(v,goodFrom,infoFrom,warnFrom float64) string {
	switch {case v>=goodFrom:return good;case v>=infoFrom:return info;case v>=warnFrom:return warn;default:return danger}
}

func number(v any) (float64,bool) {return jsonx.Number(v)}

func poolValue(v obj,weekly bool) (float64,bool) {
	if weekly{return number(pick(v["weeklyRemainingPct"],v["remainingWeeklyPct"]))}
	return number(v["remainingPct"])
}

func percent(n float64) int {return int(math.Round(min(100,max(0,n))))}

func quotaPct(v obj,key string) (int,bool) {
	if v==nil{return 0,false}
	active:=jsonx.Obj(v["activePool"])
	weekly:=strings.HasSuffix(key,"_weekly")
	if key=="quota_auto" {
		minimum:=101.0
		add:=func(p obj,weekly bool){if n,ok:=poolValue(p,weekly);ok {minimum=min(minimum,n)}}
		add(active,false);add(active,true)
		if minimum>100 {add(jsonx.Obj(v["weekly"]),false)}
		if minimum>100 {for _,p:=range quotaRows(v){add(p,false);add(p,true)}}
		return percent(minimum),minimum<=100
	}
	family:="Gemini"
	if strings.HasPrefix(key,"claude") {family="Claude & GPT"}
	if strings.HasPrefix(key,"argon") {family="Argon"}
	for _,p:=range append([]obj{active},quotaRows(v)...) {
		k:=quotaFamily(jsonx.First(p["poolKey"],p["family"],p["poolLabel"]))
		if k==family {if n,ok:=poolValue(p,weekly);ok {return percent(n),true}}
	}
	return 0,false
}

func gauge(label string,pct int,isContext bool,style string,color bool) string {
	raw:=fmt.Sprintf("%s %d%%",label,pct)
	if !color {return raw}
	paint,bg,fillFg:=good,"\x1b[48;2;24;96;68m","\x1b[38;2;210;244;228m"
	if isContext {paint,bg,fillFg=blue,"\x1b[48;2;36;72;128m","\x1b[38;2;216;230;250m"}
	switch {
	case isContext && pct>=88 || !isContext && pct<=15:paint,bg,fillFg=danger,"\x1b[48;2;124;42;48m","\x1b[38;2;254;222;224m"
	case isContext && pct>=70 || !isContext && pct<=30:paint,bg,fillFg=warn,"\x1b[48;2;116;84;22m","\x1b[38;2;254;240;199m"
	}
	f:=paint
	if isContext && paint==blue {f=bright}
	if isContext || paint==danger || paint==warn {f=bold+f}
	if style=="compact" {return muted+label+" "+f+strconv.Itoa(pct)+"%"+reset}
	if style=="bar" {
		n:=int(math.Round(float64(pct)/100*8))
		return muted+label+" "+paint+strings.Repeat("━",n)+dim+strings.Repeat("─",8-n)+" "+f+strconv.Itoa(pct)+"%"+reset
	}
	text:=[]rune(fmt.Sprintf(" %s %3s ",label,strconv.Itoa(pct)+"%"))
	prefix:=len([]rune(" "+label+" "))
	fill:=float64(width(string(text)))*float64(pct)/100
	track:= "\x1b[48;2;36;40;50m"
	var out strings.Builder
	col:=0
	last:=""
	for i,r:=range text {
		n:=runeWidth(r)
		filled:=pct>0 && (i==0 || float64(col)+float64(n)/2<=fill)
		if i==len(text)-1 && pct<96 {filled=false}
		if pct==100 {filled=true}
		paint:=track+"\x1b[38;2;176;186;202m"
		if filled {paint=bg+fillFg}
		if i>=prefix {
			paint=track+bold+"\x1b[38;2;238;242;248m"
			if filled {paint=bg+bold+"\x1b[38;2;248;250;252m"}
		}
		if paint!=last {out.WriteString(paint);last=paint}
		out.WriteRune(r);col+=n
	}
	out.WriteString(reset)
	return out.String()
}

func valueFor(key string,c capsule) any {
	switch key {
	case "context":return c.used
	case "tps":if jsonx.Num(c.tps)>0 {return c.tps}
	case "avg_tps":if jsonx.Num(c.avg)>0 {return c.avg}
	case "ttft":if c.ttft!=nil && jsonx.Num(c.ttft)>=0 {return c.ttft}
	case "cost":return c.stepCost
	case "session_cost":return c.sessionCost
	case "cache_hit":return c.hit
	case "session_tokens":return c.tokens
	default:if p,ok:=quotaPct(c.quotas,key);ok {return p}
	}
	return nil
}

func renderSlot(key string,c capsule,slots []string,lang languageCopy,o options) string {
	v:=valueFor(key,c)
	n,ok:=number(v);ok=ok&&c.has
	prefix,txt,color:="","",muted
	switch key {
	case "context":
		if ok {return gauge(lang.ctx,percent(n),true,o.gauge,o.color)}
		txt=lang.ctx+" --%"
	case "tps","avg_tps":
		if key=="avg_tps" && slices.Contains(slots,"tps"){prefix=lang.avg}
		if ok {
			if n>=100 {txt=fmt.Sprintf("%.0f t/s",math.Round(n))} else {txt=fmt.Sprintf("%.1f t/s",n)}
			color=shade(n,60,35,20);if key=="tps"{color=bold+color}
		} else if key=="avg_tps"{txt="-- t/s"} else if c.running {txt,color=lang.gen,info} else {txt=lang.idle}
	case "ttft":
		txt="--s"
		if ok {
			color=normal
			switch {case n<1:txt=fmt.Sprintf("%.2fs",n);case n<100:txt=fmt.Sprintf("%.1fs",n);default:txt=fmt.Sprintf("%.0fs",math.Round(n))}
			if n>=30 {color=danger} else if n>=18 {color=warn}
		}
	case "cost","session_cost":
		txt="--"
		if key=="session_cost" && slices.Contains(slots,"cost"){prefix=lang.sum}
		if ok {
			color=normal
			switch {case n<=0:txt="$0.00";case n<.001:txt="<$0.001";case n<1:txt=fmt.Sprintf("$%.3f",n);case n<100:txt=fmt.Sprintf("$%.2f",n);default:txt=fmt.Sprintf("$%.0f",math.Round(n))}
			if key=="cost" {if n>=.3 {color=danger} else if n>=.15 {color=warn}}
		}
	case "cache_hit":
		prefix,txt=lang.cache,"--%"
		if ok {txt=fmt.Sprintf("%d%%",percent(n));color=shade(n,85,65,30)}
	case "session_tokens":
		txt="-- tok"
		if ok {
			color=normal
			switch {case n>=1e9:txt=fmt.Sprintf("%.2fB tok",n/1e9);case n>=1e6:txt=fmt.Sprintf("%.1fM tok",n/1e6);case n>=1000:txt=fmt.Sprintf("%.1fk tok",n/1000);default:txt=fmt.Sprintf("%.0f tok",math.Round(n))}
		}
	default:
		prefix=map[string]string{"gemini_5h":"G5h","gemini_weekly":"G"+lang.week,"argon_weekly":"A"+lang.week,
			"claude_5h":"C5h","claude_weekly":"C"+lang.week,"quota_auto":lang.quota}[key]
		if ok {return gauge(prefix,percent(n),false,o.gauge,o.color)}
		if key=="quota_auto" {prefix,txt="",lang.empty} else {txt=" --%"}
	}
	return tint(prefix+txt,color,o.color)
}

func anomalyTag(a obj,o options) string {
	n:=int(jsonx.Int(a["count"]));if n<=0 || !o.anomaly {return ""}
	k:=jsonx.Str(a["primaryKind"])
	labels:=map[string]string{"rate_limit":"429x","timeout":"TO","disconnect":"Drop","capacity":"503","upstream":"500","model_output":"Fix","safety":"Safe","mixed":"Warn"}
	label:=jsonx.First(labels[k],"Err")
	if o.language=="zh-CN" {
		zh:=map[string]string{"rate_limit":"限流","timeout":"超时","disconnect":"断连","capacity":"503","upstream":"500","model_output":"纠偏","safety":"过滤","auth_or_model":"受限","mixed":"异常"}
		label=jsonx.First(zh[k],"报错")
	}
	if (k=="capacity" || k=="upstream") && n>1 {if o.language=="en-US" || o.language=="vi-VN" {label+="x"}else{label+="×"}}
	if (k!="capacity" && k!="upstream") || n>1 {label+=strconv.Itoa(n)}
	color:=warn;if a["severity"]=="danger" || k=="rate_limit" || k=="auth_or_model" {color=danger}
	return tint("! "+label,bold+color,o.color)
}

func modelParts(model,effort string) (string,string) {
	model,effort=clean(model),strings.ToLower(clean(effort))
	if at:=effortSuffix.FindStringSubmatchIndex(model);len(at)>0 {
		if effort=="" {effort=strings.ToLower(model[at[2]:at[3]])}
		model=strings.TrimSpace(model[:at[0]])
	}
	return model,effort
}

func compose(left,center,right string,cols int) string {
	l,c,r:=width(left),width(center),width(right)
	switch {
	case left!="" && right!="":
		free:=cols-l-c-r
		if free<4{return ""}
		return left+strings.Repeat(" ",free/2)+center+strings.Repeat(" ",free-free/2)+right
	case left!="":
		free:=cols-l-c
		if free<2{return ""}
		return left+strings.Repeat(" ",min(free,max(2,(cols-c)/2-l)))+center
	case right!="":
		free:=cols-c-r
		if free<2{return ""}
		before:=min(free-2,max(0,(cols-c)/2))
		return strings.Repeat(" ",before)+center+strings.Repeat(" ",free-before)+right
	default:
		if c<=cols{return center}
		return ""
	}
}

var slotPriority=map[string]int{"context":100,"tps":90,"quota_auto":80,"gemini_5h":78,"claude_5h":76,"ttft":70,"session_cost":60,
	"cost":58,"cache_hit":50,"avg_tps":45,"session_tokens":40,"gemini_weekly":35,"argon_weekly":33,"claude_weekly":30}

func format(c capsule,o options) string {
	lang,ok:=copies[o.language];if !ok {lang=copies["en-US"]}
	slots:=slices.Clone(o.slots);if len(slots)==0 {slots=slices.Clone(settings.Presets["balanced"])}
	if c.has && len(slots)>1 {
		if _,ok:=quotaPct(c.quotas,"argon_weekly");!ok {slots=slices.DeleteFunc(slots,func(k string)bool{return k=="argon_weekly"})}
	}
	if c.steps!=nil && jsonx.Int(c.steps)==0 {
		s:=make([]string,0,len(slots))
		for _,k:=range slots {if k=="tps" || valueFor(k,c)!=nil {s=append(s,k)}}
		if len(s)>0 {slots=s}
	}
	dot:=""
	if o.multi {
		label:=fmt.Sprintf("%d %s",c.roots,lang.active)
		if c.roots>0 && c.subs>0 {label+=fmt.Sprintf(" · %d %s",c.subs,lang.sub)}
		dot="● "+label
		if o.color {
			d,fg:=idleDot,dim
			if c.roots>0 {d,fg=good,normal;if c.waiting {d=warn}}
			dot=d+"● "+fg+label+reset
		}
	}
	sep:=tint(" | ",sepColor,o.color)
	if o.gauge!="compact" && o.gauge!="bar" {o.gauge="pill"}
	build:=func(keys []string,style string,anomaly bool,spaces string)string{
		cop:=o;cop.gauge=style
		parts:=make([]string,0,len(keys)+1)
		for _,k:=range keys {parts=append(parts,renderSlot(k,c,keys,lang,cop))}
		if anomaly {
			if a:=anomalyTag(c.anomaly,o);a!="" {parts=append(parts,a)}
		}
		body:=strings.Join(parts,sep)
		if dot!="" && spaces!="" {return dot+spaces+body}
		return body
	}
	regular:=build(slots,o.gauge,true,"   ")
	if o.width<=0 {return regular}
	cols:=min(4096,o.width)-1
	left:="? for shortcuts"
	if s:=clean(o.vim);s!="" {left=strings.ToUpper(s)+" · "+left}
	left=tint(left,chrome,o.color)
	short:=tint("?",chrome,o.color)
	model,effort:=modelParts(o.model,o.effort)
	mode:=strings.ToLower(clean(o.mode))
	modeColor:=map[string]string{"auto":"\x1b[38;2;234;179;8m","plan":blue,"accept-edits":good,"edit":good,"best-of-n":"\x1b[38;2;192;132;252m"}[mode]
	right:=[]string{}
	if mode!="" {right=append(right,tint(mode,jsonx.First(modeColor,chrome),o.color))}
	if model!="" {right=append(right,tint(model,chrome,o.color))}
	shortRight:=strings.Join(right,tint(" · ",chrome,o.color))
	if effort!="" {right=append(right,tint(effort,chrome,o.color))}
	fullRight:=strings.Join(right,tint(" · ",chrome,o.color))
	for len(slots)>0 {
		for _,style:=range []string{o.gauge,"compact"} {
			long,compact:=build(slots,style,true,"   "),build(slots,style,true,"  ")
			for _,v:=range [][3]string{{left,long,fullRight},{short,long,fullRight},{short,compact,shortRight},{"",compact,shortRight}} {
				if l:=compose(v[0],v[1],v[2],cols);l!="" {return l}
			}
			if style=="compact" {break}
		}
		if len(slots)==1 {break}
		drop:=0
		for i,k:=range slots {if slotPriority[k]<=slotPriority[slots[drop]]{drop=i}}
		slots=slices.Delete(slots,drop,drop+1)
	}
	if width(regular)<=cols{return regular}
	small:=build(slots,"compact",false,"   ")
	if width(small)<=cols{return small}
	return build(slots,"compact",false,"")
}

func jsonValue(c capsule,o options,now time.Time) obj {
	model,effort:=modelParts(o.model,o.effort)
	pools:=[]obj{}
	for _,p:=range quotaRows(c.quotas) {
		pools=append(pools,obj{"poolKey":jsonx.First(p["poolKey"],p["family"]),"remaining5hPct":p["remainingPct"],
			"remainingWeeklyPct":p["weeklyRemainingPct"],"reset5h":p["resetTime"],"resetWeekly":p["weeklyResetTime"]})
	}
	var quota any
	if n,ok:=quotaPct(c.quotas,"quota_auto");ok {quota=n}
	return obj{"timestamp":jsonx.ISO(now),"hasTelemetry":c.has,"isRunning":c.running,"hasWaiting":c.waiting,
		"runningCount":c.roots,"runningSubCount":c.subs,"stepCount":c.steps,
		"model":obj{"displayName":model,"effort":effort,"cycleMode":strings.TrimSpace(o.mode)},
		"speed":obj{"tps":c.tps,"avgTps":c.avg,"ttftSec":c.ttft},
		"cost":obj{"stepUsd":c.stepCost,"sessionUsd":c.sessionCost},
		"cache":obj{"hitPct":c.hit,"latestPromptTokens":c.prompt,"sessionTokens":c.tokens},
		"context":obj{"usedPct":c.used},"quotas":obj{"autoRemainingPct":quota,"pools":pools},"latestAnomaly":c.anomaly}
}
