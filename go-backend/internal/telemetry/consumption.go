package telemetry

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/ledger"
)

type window struct { key,label string; from,to int64; pool string }

var presetKeys=[]string{"all","cycle","5h","today","24h","week","7d","14d","30d"}

func windowFor(key string, now time.Time, start,end int64,p *quotaPool) window {
	now=now.Local()
	n:=now.UnixMilli()
	day:=time.Date(now.Year(),now.Month(),now.Day(),0,0,0,0,now.Location())
	week:=day.AddDate(0,0,-(int(day.Weekday())+6)%7).UnixMilli()
	var h,w *quotaWindow
	if p!=nil {h,w=p.hours,p.weekly}
	switch key {
	case "cycle":
		if p!=nil {
			if w!=nil && jsonx.Millis(w.reset)>n {week=cycleStart(w,n,7*24*time.Hour)}
			return window{key,"当前周期",week,n,p.key}
		}
		return window{key,"本周",week,n,""}
	case "5h":return window{key,"近 5 小时",cycleStart(h,n,5*time.Hour),n,""}
	case "today":return window{key,"今日",day.UnixMilli(),n,""}
	case "24h":return window{key,"近 24 小时",now.Add(-24*time.Hour).UnixMilli(),n,""}
	case "week":if w!=nil {week=cycleStart(w,n,7*24*time.Hour)};return window{key,"本周",week,n,""}
	case "7d":return window{key,"近 7 天",day.AddDate(0,0,-6).UnixMilli(),n,""}
	case "14d":return window{key,"近 14 天",day.AddDate(0,0,-13).UnixMilli(),n,""}
	case "30d":return window{key,"近 30 天",day.AddDate(0,0,-29).UnixMilli(),n,""}
	case "custom":if end<=0 {end=n};return window{key,"自定义时段",max(0,min(start,end)),max(start,end),""}
	default:return window{"all","全部时间",0,n,""}
	}
}

func (w window) contains(at int64,p *quotaPool) bool {
	return at>=w.from && at<=w.to && (w.pool=="" || p!=nil && w.pool==p.key)
}

func (w window) object() obj {
	v:=obj{"key":w.key,"label":w.label,"startMs":w.from,"endMs":w.to}
	if w.pool!="" {v["pool"]=w.pool}
	if w.key=="cycle" && w.pool=="" {v["isFallbackWeek"]=true}
	return v
}

type detailUsage struct {
	totals
	models modelRows
	last int64
}

func (u *detailUsage) add(s ledger.Step,m model,c cost) {
	u.totals.add(s,c);u.last=max(u.last,s.Created)
	if u.models==nil {u.models=make(modelRows)}
	u.models.add(s,m,c)
}

func (u detailUsage) value() obj {
	v:=u.object();v["models"]=u.models.objects();return v
}

type periodSummary struct {
	window
	account,session totals
	seen map[string]bool
	members bool
}

func (p *periodSummary) add(s ledger.Step,c cost,root,active string) {
	p.account.add(s,c)
	p.seen[root]=true
	if root==active {p.session.add(s,c);p.members=true}
}

func (p periodSummary) accountValue() obj {return p.account.consumption(len(p.seen))}
func (p periodSummary) sessionValue() obj {n:=0;if p.members {n=1};return p.session.consumption(n)}

type windowDetail struct {
	window
	trend map[int64]*detailUsage
	source,convos map[string]*detailUsage
	models modelRows
	bin time.Duration
}

func trendBin(w window) time.Duration {
	span:=max(0,w.to-w.from)
	switch {
	case span<=time.Hour.Milliseconds():return 5*time.Minute
	case span<=(48*time.Hour).Milliseconds():return time.Hour
	case span>(120*24*time.Hour).Milliseconds():return 30*24*time.Hour
	default:return 24*time.Hour
	}
}

func newWindowDetail(w window, lower int64) *windowDetail {
	if w.from==0 && lower>0 {w.from=lower}
	return &windowDetail{window:w,trend:make(map[int64]*detailUsage),source:make(map[string]*detailUsage),
		convos:make(map[string]*detailUsage),models:make(modelRows),bin:trendBin(w)}
}

func bucketFor[K comparable](m map[K]*detailUsage,key K)*detailUsage {
	u:=m[key];if u==nil {u=&detailUsage{};m[key]=u};return u
}

func (d *windowDetail) add(s ledger.Step,m model,c cost,root,source string) {
	d.models.add(s,m,c)
	bucketFor(d.source,source).add(s,m,c)
	bucketFor(d.convos,root).add(s,m,c)
	step:=d.bin.Milliseconds()
	if s.Created>0 {
		// Anchoring bins at the requested local start avoids crossing midnight.
		at:=d.from+max(0,s.Created-d.from)/step*step
		bucketFor(d.trend,at).add(s,m,c)
	}
}

func workspaceLabel(raw string) (string,string) {
	if u,err:=url.Parse(raw);err==nil && u.Scheme=="file" {
		raw=u.Path
		if len(raw)>2 && raw[0]=='/' && raw[2]==':' {raw=raw[1:]}
		if u.Host!="" {raw="//"+u.Host+raw}
	}
	if raw=="" {return "",""}
	return path.Base(strings.TrimRight(strings.ReplaceAll(raw,"\\","/"),"/")),raw
}

func sourceName(k string)string {
	switch k {
	case "ide":return "Antigravity IDE"
	case "cli":return "Antigravity CLI"
	case "desktop":return "Antigravity Desktop"
	case "ssh":return "Remote SSH"
	default:return "Standalone"
	}
}

func (d *windowDetail) fill(out obj,summaries map[string]ledger.Summary) {
	series:=[]obj{}
	bin:=d.bin.Milliseconds()
	end:=d.to
	at:=d.from
	if at==0 && len(d.trend)==0 {at=end}
	if count:=(end-at)/bin;count>180 {at+=(count-180)*bin}
	labelLayout,granularity:="01/02","day"
	if d.bin<=time.Hour {labelLayout="15:04";granularity="hour";if d.bin<time.Hour {granularity="minute"}}
	for ;at<=end && len(series)<=180;at+=bin {
		v:=detailUsage{}.value()
		if u:=d.trend[at];u!=nil {v=u.value()}
		t:=time.UnixMilli(at).Local()
		v["index"],v["startMs"],v["endMs"],v["granularity"],v["label"],v["fullLabel"],v["tokens"]=len(series),at,min(end,at+bin),granularity,t.Format(labelLayout),t.Format("2006-01-02 15:04"),v["totalTokens"]
		series=append(series,v)
		if end-at<bin {break}
	}
	type workspace struct { detailUsage; name,path,id string; count int }
	ws:=make(map[string]*workspace)
	convos:=make([]obj,0,len(d.convos))
	for id,u:=range d.convos {
		s:=summaries[id]
		out:=u.value()
		out["cascadeId"],out["title"],out["appSource"],out["sourceName"]=jsonx.First(s.ID,id),jsonx.First(s.Title,id),s.Source,sourceName(s.Source)
		out["lastTimestampMs"],out["cacheHitPct"],out["canJump"]=u.last,cacheHit(u.input,u.cached),!s.Archived
		convos=append(convos,out)
		label,p:=workspaceLabel(s.Workspace)
		key:=strings.ToLower(p);w:=ws[key]
		if w==nil {w=&workspace{name:label,path:p};ws[key]=w}
		w.count++
		w.totals=combine(w.totals,u.totals)
		if u.last>=w.last {w.last,w.id=u.last,jsonx.First(s.ID,id)}
		if w.models==nil {w.models=make(modelRows)}
		for k,v:=range u.models {
			if m:=w.models[k];m!=nil {m.totals=combine(m.totals,v.totals)} else if len(w.models)<256 {copy:=*v;w.models[k]=&copy}
		}
	}
	workspaces:=make([]obj,0,len(ws))
	for k,w:=range ws {
		v:=w.value()
		v["workspaceKey"],v["label"],v["workspacePath"],v["isUnbound"],v["sessionCount"]=jsonx.First(k,"__unbound__"),jsonx.First(w.name,"未绑定工作区"),w.path,k=="",w.count
		v["lastTimestampMs"],v["latestCascadeId"],v["canJump"],v["cacheHitPct"]=w.last,w.id,w.id!="",cacheHit(w.input,w.cached)
		workspaces=append(workspaces,v)
	}
	sources:=make([]obj,0,len(d.source))
	for k,u:=range d.source {v:=u.value();v["name"],v["appSource"]=sourceName(k),k;sources=append(sources,v)}
	order:=func(list []obj, key string)[]obj{
		slices.SortFunc(list,func(a,b obj)int{if n:=cmp.Compare(jsonx.Int(b["totalTokens"]),jsonx.Int(a["totalTokens"]));n!=0{return n};return cmp.Compare(jsonx.Str(a[key]),jsonx.Str(b[key]))})
		return list[:min(20,len(list))]
	}
	out["selectedRange"],out["trendSeries"],out["sourcesBreakdown"],out["topConversations"],out["topWorkspaces"]=d.window.object(),series,order(sources,"name"),order(convos,"cascadeId"),order(workspaces,"workspaceKey")
}

func combine(a,b totals) totals {
	return totals{a.calls+b.calls,a.unpriced+b.unpriced,a.input+b.input,a.cached+b.cached,a.output+b.output,a.thinking+b.thinking,
		a.response+b.response,a.cost+b.cost,a.saved+b.saved}
}

type consumptionResult struct { value, ranges obj; models []obj }

func computeSession(ctx context.Context,store *ledger.Store,index map[string]ledger.Summary,rootOf map[string]string,active,
	account string,opt Options,q quotaState,pool *quotaPool,r *resolver,now time.Time) (obj,obj,error) {
	w:=windowFor(opt.Range,now,opt.Start,opt.End,pool)
	per:=make(map[string]*periodSummary,len(presetKeys))
	for _,k:=range presetKeys {per[k]=&periodSummary{window:windowFor(k,now,0,0,pool)}}
	var selected totals
	if active!="" {
		for id,root:=range rootOf {
			if root!=active {continue}
			c:=index[id]
			err:=store.Walk(ctx,c.ID,false,func(_ string,s ledger.Step){
				owner:=jsonx.First(s.Account,c.Account)
				if account!="" && owner!="" && !strings.EqualFold(account,owner) || s.Input+s.Output+s.Cached<=0 {return}
				m:=r.Model(s);price:=costOf(s,m)
				p:=q.modelPool(m)
				if w.contains(s.Created,p) {selected.add(s,price)}
				for _,preset:=range per {
					if preset.contains(s.Created,p) {preset.session.add(s,price);preset.members=true}
				}
			})
			if err!=nil {return nil,nil,err}
		}
	}
	n:=0;if selected.calls>0 {n=1}
	out:=obj{}
	for k,v:=range per {out[k]=v.sessionValue()}
	return selected.consumption(n),out,nil
}

func computeConsumption(ctx context.Context,store *ledger.Store,index map[string]ledger.Summary,rootOf map[string]string,active,account string,
	opt Options,q quotaState,pool *quotaPool,r *resolver,now time.Time,rev int64) (consumptionResult,error) {
	selected:=windowFor(opt.Range,now,opt.Start,opt.End,pool)
	per:=make(map[string]*periodSummary,len(presetKeys))
	for _,k:=range presetKeys {per[k]=&periodSummary{window:windowFor(k,now,0,0,pool),seen:make(map[string]bool)}}
	sel:=&periodSummary{window:selected,seen:make(map[string]bool)}
	lower:=now.UnixMilli()
	for _,c:=range index {
		if c.Created>0 {lower=min(lower,c.Created)} else if c.Modified>0 {lower=min(lower,c.Modified)}
	}
	// Leave room for the earliest retained accounting steps when Node metadata
	// only records the last modification of a conversation.
	if lower<now.UnixMilli() {lower=time.UnixMilli(lower).Local().AddDate(0,0,-1).UnixMilli()}
	detail:=newWindowDetail(selected,lower)
	graphs:=make(map[string]*windowDetail)
	if opt.Scope=="consumption-presets" {
		for _,k:=range []string{"all","cycle","today","24h","7d","14d","30d"} {graphs[k]=newWindowDetail(per[k].window,lower)}
	}
	local:=now.Local()
	var month [12]detailUsage
	err:=store.Walk(ctx,"",false,func(id string,s ledger.Step){
		cid:=strings.ToLower(id); c:=index[cid]
		owner:=jsonx.First(s.Account,c.Account)
		if account!="" && owner!="" && !strings.EqualFold(account,owner) {return}
		if s.Input+s.Output+s.Cached<=0 {return}
		root:=rootOf[cid];if root=="" {root=cid}
		m:=r.Model(s);price:=costOf(s,m);p:=q.modelPool(m)
		if p!=nil {
			n:=now.UnixMilli()
			if p.hours!=nil && s.Created>=cycleStart(p.hours,n,5*time.Hour) && s.Created<=n {p.useHours.add(s,price)}
			if p.weekly!=nil && s.Created>=cycleStart(p.weekly,n,7*24*time.Hour) && s.Created<=n {p.useWeekly.add(s,price)}
		}
		if selected.contains(s.Created,p) {sel.add(s,price,root,active);detail.add(s,m,price,root,c.Source)}
		for k,preset:=range per {
			if !preset.contains(s.Created,p) {continue}
			preset.add(s,price,root,active)
			if d:=graphs[k];d!=nil {d.add(s,m,price,root,c.Source)}
		}
		t:=time.UnixMilli(s.Created).In(local.Location())
		if t.Year()==local.Year() {month[int(t.Month())-1].add(s,m,price)}
	})
	out:=obj{"revision":rev,"session":sel.sessionValue(),"account":sel.accountValue(),"presets":obj{}}
	presets:=jsonx.Obj(out["presets"])
	for k,p:=range per {presets[k]=obj{"label":p.label,"session":p.sessionValue(),"account":p.accountValue()}}
	detail.fill(out,index)
	monthly:=make([]obj,12)
	for i,m:=range month {v:=m.value();v["month"],v["label"]=i+1,fmt.Sprintf("%d月",i+1);monthly[i]=v}
	out["monthlyYear"],out["monthlySeries"]=local.Year(),monthly
	ranges:=obj{}
	for k,d:=range graphs {
		p:=per[k]
		v:=obj{"revision":rev,"session":p.sessionValue(),"account":p.accountValue(),"modelBreakdown":d.models.objects()}
		d.fill(v,index);ranges[k]=v
	}
	return consumptionResult{out,ranges,detail.models.objects()},err
}
