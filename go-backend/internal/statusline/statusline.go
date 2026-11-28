// Package statusline reads a short local trajectory tail and renders the agy TUI capsule.
package statusline

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"usage-monitor/internal/fsatomic"
	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/ledger"
	"usage-monitor/internal/nodefallback"
	"usage-monitor/internal/paths"
	"usage-monitor/internal/settings"
	"usage-monitor/internal/telemetry"
)

type obj = jsonx.Object

type options struct {
	slots []string
	multi,anomaly,color bool
	language,gauge,model,effort,mode,vim string
	width int
}

type flags struct {
	install,uninstall,json,help,noColor bool
	slots *string
	preset,lang,gauge string
	multi,anomaly *bool
}

func parse(args []string) flags {
	var o flags
	for i:=0;i<len(args);i++ {
		key,v,joined:=strings.Cut(args[i],"=")
		get:=func()string{
			if !joined && i+1<len(args) && !strings.HasPrefix(args[i+1],"-") {i++;v=args[i]}
			return strings.TrimSpace(v)
		}
		b:=true
		switch key {
		case "-h","--help":o.help=true
		case "--install":o.install=true
		case "--uninstall":o.uninstall=true
		case "--slots":v:=get();o.slots=&v
		case "--preset":o.preset=strings.ToLower(get())
		case "--multi","--show-multi":o.multi=&b
		case "--no-multi","--hide-multi":b=false;o.multi=&b
		case "--anomaly","--show-anomaly":o.anomaly=&b
		case "--no-anomaly","--hide-anomaly":b=false;o.anomaly=&b
		case "--lang":o.lang=get()
		case "--style":o.gauge=get()
		case "--no-color":o.noColor=true
		case "--json":o.json=true
		}
	}
	return o
}

func readInput(ctx context.Context,r io.Reader) obj {
	if f,ok:=r.(*os.File);ok {
		if s,err:=f.Stat();err==nil && s.Mode()&os.ModeCharDevice!=0 {return nil}
	}
	out:=make(chan obj,1)
	go func(){
		var v obj
		if err:=json.NewDecoder(io.LimitReader(r,256<<10)).Decode(&v);err!=nil {v=nil}
		out<-v
	}()
	timer:=time.NewTimer(220*time.Millisecond);defer timer.Stop()
	select {case v:=<-out:return v;case <-timer.C:return nil;case <-ctx.Done():return nil}
}

var cidPattern=regexp.MustCompile(`(?i)(^|[/\\])([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})([/\\]|$)`)
func idFrom(v obj) string {
	for _,s:=range []string{
		jsonx.First(v["conversation_id"],v["conversationId"],v["session_id"],v["sessionId"],os.Getenv("ANTIGRAVITY_CONVERSATION_ID")),
		jsonx.First(v["transcript_path"],v["transcriptPath"]),
	} {
		if m:=cidPattern.FindStringSubmatch(s);len(m)>2 {return strings.ToLower(m[2])}
	}
	return ""
}

func freshest(p paths.Paths) obj {
	files:=[]string{p.File(settings.StatusSnapshot)}
	for _,name:=range []string{"antigravity","antigravity-cli","antigravity-ide"} {
		f:=filepath.Join(paths.PanelData(filepath.Join(p.Gemini,name)),settings.StatusSnapshot)
		if !slices.Contains(files,f){files=append(files,f)}
	}
	var best obj
	for _,f:=range files {
		var v obj
		if fsatomic.ReadJSON(f,&v)==nil && (best==nil || jsonx.Int(v["updatedAtMs"])>jsonx.Int(best["updatedAtMs"])) {best=v}
	}
	return best
}

type capsule struct {
	has,running,waiting bool
	roots,subs int
	steps any
	used,tps,avg,ttft,stepCost,sessionCost,hit,prompt,tokens any
	quotas obj
	anomaly obj
}

func pick(v ...any) any {for _,x:=range v {if x!=nil {return x}};return nil}

func quotasFrom(v obj) obj {
	pools:=[]obj{}
	for k,b:=range jsonx.Obj(v["quota"]) {
		q:=jsonx.Obj(b)
		n,ok:=jsonx.Number(pick(q["remaining_fraction"],q["remainingFraction"]));if !ok || q["disabled"]==true {continue}
		fam:=quotaFamily(k);if fam=="" {fam="Gemini"}
		pools=append(pools,obj{"poolKey":fam,"poolLabel":k,"remainingPct":math.Round(100*min(1,max(0,n))),
			"resetTime":pick(q["reset_time"],q["resetTime"])})
	}
	if len(pools)==0 {return nil}
	return obj{"pools":pools}
}

func quotaFamily(name string) string {
	s:=strings.ToLower(name)
	switch {
	case strings.Contains(s,"carbon"):return "Carbon"
	case strings.Contains(s,"argon"):return "Argon"
	case strings.Contains(s,"claude")||strings.Contains(s,"gpt")||strings.Contains(s,"third.party")||strings.Contains(s,"third-party"):return "Claude & GPT"
	case strings.Contains(s,"gemini"):return "Gemini"
	}
	return ""
}

func quotaRows(v obj) []obj {
	if p,ok:=v["pools"].([]obj);ok {return p}
	var out []obj
	for _,p:=range jsonx.Arr(v["pools"]) {out=append(out,jsonx.Obj(p))}
	return out
}

func activeQuotas(quotas obj,model string) obj {
	if quotas==nil {return nil}
	pool:=jsonx.Obj(quotas["activePool"])
	k:=quotaFamily(model)
	var match obj
	for _,p:=range quotaRows(quotas) {
		if k=="" || jsonx.Str(p["poolKey"])==k {
			if match==nil || jsonx.Num(pick(p["remainingPct"],p["weeklyRemainingPct"]))<jsonx.Num(pick(match["remainingPct"],match["weeklyRemainingPct"])) {match=p}
		}
	}
	if match!=nil && (pool==nil || k!="" && pool["poolKey"]!=k) {pool=match}
	if pool==nil {for _,p:=range quotaRows(quotas) {pool=p;break}}
	quotas["activePool"]=pool
	return quotas
}

func merge(in obj,local ledger.Summary,metrics,snapshot obj,now int64) capsule {
	state:=strings.ToLower(strings.TrimSpace(jsonx.Str(in["agent_state"])))
	wait:=in["waiting_for_approval"]==true || in["awaiting_approval"]==true || in["has_pending_approval"]==true ||
		state=="ask" || state=="pending_user"
	for _,word:=range []string{"wait","approv","confirm","permission","consent","review"} {if strings.Contains(state,word){wait=true}}
	running:=slices.Contains(strings.Fields("running streaming executing thinking working tool_use tool_executing generating"),state)
	localFresh:=local.Modified>0 && now-local.Modified<=10*time.Minute.Milliseconds()
	localLive:=localFresh && (local.Running() || local.Status=="waiting")
	age:=max(0,now-jsonx.Int(snapshot["updatedAtMs"]))
	fresh:=snapshot!=nil && age<=20*time.Second.Milliseconds()
	a:=jsonx.Obj(snapshot["activeConversation"])
	if !fresh || local.ID!="" && !strings.EqualFold(jsonx.Str(a["cascadeId"]),local.ID) {a=nil}
	roots,subs:=0,0
	if fresh {
		roots,subs=int(jsonx.Int(snapshot["runningCount"])),int(jsonx.Int(snapshot["runningSubCount"]))
		if local.ID=="" || local.Modified<=jsonx.Int(snapshot["updatedAtMs"]) {wait=wait || snapshot["hasWaiting"]==true} else {
			for _,s:=range jsonx.Arr(snapshot["waitingCascadeIds"]){if id:=jsonx.Str(s);id!="" && !strings.EqualFold(id,local.ID){wait=true;break}}
		}
	}
	if running || wait || localLive || a["isRunning"]==true {roots=max(roots,1)}
	liveSubs:=0
	for _,s:=range jsonx.Arr(in["subagents"]) {
		v:=jsonx.Obj(s)
		state:=strings.ToUpper(jsonx.First(v["state"],v["status"]))
		if !strings.Contains(state,"KILLED")&&!strings.Contains(state,"DONE")&&!strings.Contains(state,"COMPLETED") {liveSubs++}
	}
	window:=jsonx.Obj(in["context_window"])
	var stdinPct,tokens any
	if n,ok:=jsonx.Number(window["used_percentage"]);ok {stdinPct=min(100,max(0,n))}
	if window["total_input_tokens"]!=nil || window["total_output_tokens"]!=nil {tokens=jsonx.Int(window["total_input_tokens"])+jsonx.Int(window["total_output_tokens"])}
	ctx:=jsonx.Obj(metrics["context"])
	used:=pick(stdinPct,ctx["compactionUsedPct"],a["usedPct"])
	if metrics["reportedLimit"]==true && ctx["compactionUsedPct"]!=nil {used=ctx["compactionUsedPct"]}
	q:=jsonx.Obj(snapshot["quotas"])
	if age>6*time.Hour.Milliseconds() || q==nil {q=quotasFrom(in)}
	m:=jsonx.Obj(in["model"])
	q=activeQuotas(q,jsonx.First(m["display_name"],m["id"],metrics["activeModelUpstream"]))
	stepCount:=pick(metrics["stepCount"],a["stepCount"])
	if stepCount==nil && in!=nil {stepCount=0}
	return capsule{has:in!=nil || metrics!=nil || a!=nil || q!=nil,running:running||wait||localLive,waiting:wait||localFresh&&local.Status=="waiting",
		roots:max(0,roots),subs:max(subs,liveSubs),steps:stepCount,used:used,
		tps:pick(metrics["latestTokPerSec"],a["latestTokPerSec"]),avg:pick(metrics["avgTokPerSec"],a["avgTokPerSec"]),ttft:pick(metrics["latestTtftSec"],a["latestTtftSec"]),
		stepCost:pick(metrics["latestStepCostUsd"],a["latestStepCostUsd"]),
		sessionCost:pick(metrics["sessionCostUsd"],jsonx.Obj(in["cost"])["total_usd"],a["sessionCostUsd"]),
		hit:pick(metrics["latestCacheHitPct"],a["latestCacheHitPct"]),prompt:pick(metrics["latestPromptTokens"],a["latestPromptTokens"]),
		tokens:pick(metrics["totalTokens"],tokens,a["totalTokens"]),quotas:q,anomaly:jsonx.Obj(pick(metrics["latestAnomaly"],a["latestAnomaly"]))}
}

func Run(ctx context.Context,p paths.Paths,args []string,input io.Reader,out,stderr io.Writer) error {
	f:=parse(args)
	if f.help {
		_,err:=fmt.Fprintln(out,"Usage: usage-monitor statusline [--slots LIST | --preset compact|balanced|full] [--multi|--no-multi] [--anomaly|--no-anomaly] [--lang LOCALE] [--style pill|bar|compact] [--no-color] [--json] [--install|--uninstall]")
		return err
	}
	if f.install || f.uninstall {return nodefallback.StatusLine(ctx,p,args,out,stderr)}
	cfg:=(&settings.Store{Paths:p}).Get()
	if cfg["enableCliStatusLine"]==false{return nil}
	in:=readInput(ctx,input)
	cli:=filepath.Join(p.Gemini,"antigravity-cli")
	id:=idFrom(in)
	now:=time.Now()
	ctxDB,stop:=context.WithTimeout(ctx,420*time.Millisecond);defer stop()
	if id=="" {id=ledger.WorkspaceConversation(ctxDB,cli,jsonx.First(in["cwd"],jsonx.Obj(in["workspace"])["current_dir"]))}
	c:=ledger.Summary{ID:id,Source:"cli"}
	var metrics obj
	if id!="" {
		file:=filepath.Join(cli,"conversations",id+".db")
		if s,err:=os.Stat(file);err==nil {
			c.File,c.Modified=file,s.ModTime().UnixMilli()
			if wal,err:=os.Stat(file+"-wal");err==nil && wal.Size()>32 {c.Modified=max(c.Modified,wal.ModTime().UnixMilli())}
		}
		if file,s:=ledger.FindTranscript(cli,id);s!=nil {c.Transcript=file;c.Modified=max(c.Modified,s.ModTime().UnixMilli())}
		if c.File!="" || c.Transcript!="" {
			var steps []ledger.Step
			c,steps,_=ledger.ReadLocal(ctxDB,c,32,nil)
			if len(steps)>0 {
				metrics=telemetry.Summarize(steps,settings.ReadCatalog(p),cfg)
				for _,s:=range steps {if jsonx.Int(s.Detail["maxContextTokens"])>0 {metrics["reportedLimit"]=true}}
			}
		}
	}
	cap:=merge(in,c,metrics,freshest(p),now.UnixMilli())
	slots:=settings.EffectiveCLISlots(cfg)
	if f.slots!=nil {
		if s:=settings.CLISlots(*f.slots);s!=nil {slots=s}
	} else if s:=settings.Presets[f.preset];s!=nil {slots=s}
	lang:=settings.Language(jsonx.First(f.lang,cfg["language"]))
	if lang=="auto" || lang=="" {
		lang=settings.Language(strings.SplitN(jsonx.First(os.Getenv("LC_ALL"),os.Getenv("LC_MESSAGES"),os.Getenv("LANG")),".",2)[0])
		if lang=="" || lang=="auto" {lang="en-US"}
	}
	m:=jsonx.Obj(in["model"])
	model:=jsonx.First(m["display_name"],m["id"])
	width:=int(jsonx.Int(in["terminal_width"]))
	if model=="" && width>0 {
		var legacy obj
		_ = fsatomic.ReadJSON(filepath.Join(cli,"settings.json"),&legacy)
		model=jsonx.Str(legacy["model"])
	}
	multi:=cfg["topbarMultiSessionMode"]
	o:=options{slots:slots,multi:multi=="show" || multi=="running_only" && cap.roots>0,anomaly:true,color:!f.noColor && os.Getenv("NO_COLOR")=="",
		language:lang,gauge:f.gauge,model:model,effort:jsonx.Str(m["effort"]),mode:jsonx.Str(in["cycle_mode"]),vim:jsonx.Str(jsonx.Obj(in["vim"])["mode"]),width:width}
	if f.multi!=nil {o.multi=*f.multi};if f.anomaly!=nil{o.anomaly=*f.anomaly}
	if f.json {return json.NewEncoder(out).Encode(jsonValue(cap,o,now))}
	_,err:=fmt.Fprintln(out,format(cap,o));return err
}
