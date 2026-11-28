package telemetry

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"time"

	"usage-monitor/internal/fsatomic"
	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/paths"
)

type quotaWindow struct {
	fraction float64
	reset string
}

type quotaPool struct {
	key,label string
	hours,weekly *quotaWindow
	models []string
	useHours,useWeekly totals
}

type quotaState struct {
	pools map[string]*quotaPool
	models map[string]string
}

func poolKey(s string) string {
	s=strings.ToLower(s)
	switch {
	case strings.Contains(s,"carbon"):return "Carbon"
	case strings.Contains(s,"argon"):return "Argon"
	case strings.Contains(s,"claude") || strings.Contains(s,"gpt") || strings.Contains(s,"third-party") || strings.Contains(s,"third party"):return "Claude & GPT"
	case strings.Contains(s,"gemini"):return "Gemini"
	}
	return ""
}

func quotaBucket(b obj,now int64) *quotaWindow {
	f,ok:=jsonx.Number(b["remainingFraction"])
	reset:=jsonx.Str(b["resetTime"])
	if b["disabled"]==true || !ok && jsonx.Millis(reset)>now {f,ok=0,true}
	if !ok {return nil}
	return &quotaWindow{min(1,max(0,f)),reset}
}

func readQuotas(raw obj,configs []any,r *resolver,now int64) quotaState {
	q:=quotaState{make(map[string]*quotaPool),make(map[string]string)}
	pool:=func(k string)*quotaPool{
		if p:=q.pools[k];p!=nil{return p}
		label:=k;if k=="Argon" || k=="Carbon" {label="Gemini 4 "+k}
		p:=&quotaPool{key:k,label:label,models:[]string{}}
		q.pools[k]=p;return p
	}
	groups:=jsonx.Arr(raw["groups"])
	if len(groups)==0 && len(jsonx.Arr(raw["buckets"]))>0 {groups=[]any{obj{"buckets":raw["buckets"]}}}
	for _,g:=range groups {
		grp:=jsonx.Obj(g)
		for _,v:=range jsonx.Arr(grp["buckets"]) {
			b:=jsonx.Obj(v); window:=quotaBucket(b,now);if window==nil {continue}
			id,name,groupName:=jsonx.Str(b["bucketId"]),jsonx.Str(b["displayName"]),jsonx.Str(grp["displayName"])
			key:=poolKey(id+" "+name+" "+groupName)
			if key=="" {key=poolKey(jsonx.Str(grp["description"]))}
			if key=="" {key=jsonx.First(groupName,id,"Other")}
			p:=pool(key)
			win:=strings.ToLower(jsonx.Str(b["window"])+" "+id+" "+name)
			isHours:=strings.Contains(win,"5h") || strings.Contains(win,"five-hour") || strings.Contains(win,"five_hour")
			explicitWeek:=strings.Contains(win,"week") || strings.Contains(win,"7d")
			reset:=jsonx.Millis(window.reset)
			if isHours || !explicitWeek && reset>0 && reset<=now+int64(6*time.Hour/time.Millisecond) {
				if p.hours==nil {p.hours=window} else if p.weekly==nil {
					p.weekly=window
					if reset>0 && reset<jsonx.Millis(p.hours.reset) {p.hours,p.weekly=p.weekly,p.hours}
				}
			} else if p.weekly==nil {p.weekly=window}
		}
	}
	samples:=make(map[string]*quotaWindow)
	for _,v:=range configs {
		cfg:=jsonx.Obj(v)
		raw:=jsonx.First(jsonx.Obj(cfg["modelOrAlias"])["model"],cfg["model"])
		m:=r.Model(modelHint(raw,jsonx.Str(cfg["label"])))
		k:=poolKey(m.id+" "+m.label+" "+m.family)
		if k=="" {continue}
		q.models[m.id]=k
		if w:=quotaBucket(jsonx.Obj(cfg["quotaInfo"]),now);w!=nil && samples[k]==nil {samples[k]=w}
	}
	match:=func(a,b *quotaWindow)bool{return a!=nil && b!=nil && math.Abs(a.fraction-b.fraction)<=.015 && math.Abs(float64(jsonx.Millis(a.reset)-jsonx.Millis(b.reset)))<=120000}
	for _,k:=range []string{"Gemini","Argon","Carbon","Claude & GPT"} {
		if q.pools[k]!=nil || samples[k]==nil {continue}
		w:=samples[k]
		if (k=="Argon" || k=="Carbon") && q.pools["Gemini"]!=nil {
			p:=q.pools["Gemini"]
			if match(w,p.hours)||match(w,p.weekly)||match(w,samples["Gemini"]) {
				for id,v:=range q.models {if v==k {q.models[id]="Gemini"}}
				continue
			}
		}
		p:=pool(k)
		if reset:=jsonx.Millis(w.reset);reset>0 && reset<=now+int64(6*time.Hour/time.Millisecond) && k!="Argon" && k!="Carbon" {p.hours=w} else {p.weekly=w}
	}
	for id,k:=range q.models {
		if p:=q.pools[k];p!=nil {p.models=append(p.models,id)}
	}
	for _,p:=range q.pools {slices.Sort(p.models)}
	return q
}

func (q quotaState) modelPool(m model) *quotaPool {
	if p:=q.pools[q.models[m.id]];p!=nil {return p}
	k:=poolKey(m.id+" "+m.short+" "+m.label+" "+m.family)
	if p:=q.pools[k];p!=nil {return p}
	if k=="Argon" || k=="Carbon" {return q.pools["Gemini"]}
	return nil
}

func quotaCycles(s totals) obj {
	v:=s.object()
	v["tokens"]=s.tokens()
	return v
}

func (p *quotaPool) value() obj {
	v:=obj{"poolKey":p.key,"poolLabel":p.label,"poolName":p.label+" 模型池","family":p.key,
		"isAvailable":p.hours!=nil||p.weekly!=nil,"has5h":p.hours!=nil,"hasWeekly":p.weekly!=nil,
		"models":p.models,"cycle5h":quotaCycles(p.useHours),"cycleWeekly":quotaCycles(p.useWeekly),
		"reservedPct":0,"reservedLeaseCount":0,"reservedExpiresAtMs":nil,
		"weeklyReservedPct":0,"weeklyReservedLeaseCount":0,"weeklyReservedExpiresAtMs":nil,
		"externalUsedPct":0,"safetyReviewUsedPct":0,"weeklyExternalUsedPct":0,"weeklySafetyReviewUsedPct":0,
		"rateEstimate":nil}
	for _,x:=range []struct{window *quotaWindow; prefix string}{{p.hours,""},{p.weekly,"weekly"}} {
		key:=func(k string)string{if x.prefix==""{return k};return x.prefix+strings.ToUpper(k[:1])+k[1:]}
		for _,k:=range []string{"remainingFraction","remainingPct","remainingIntPct","usedPct","resetTime"} {v[key(k)]=nil}
		if w:=x.window;w!=nil {
			v[key("remainingFraction")],v[key("remainingPct")],v[key("remainingIntPct")],v[key("usedPct")]=w.fraction,round(100*w.fraction,1),int(math.Floor(100*w.fraction+1e-6)),round(100*(1-w.fraction),1)
			if w.reset!="" {v[key("resetTime")]=w.reset}
		}
	}
	return v
}

func cycleStart(w *quotaWindow,now int64,d time.Duration) int64 {
	if w!=nil {
		if reset:=jsonx.Millis(w.reset);reset>now {return min(now,reset-d.Milliseconds())}
	}
	return now-d.Milliseconds()
}

func (q quotaState) active(m model,key string) *quotaPool {
	if p:=q.pools[key];p!=nil {return p}
	if p:=q.modelPool(m);p!=nil {return p}
	for _,k:=range []string{"Gemini","Argon","Carbon","Claude & GPT"} {if p:=q.pools[k];p!=nil {return p}}
	return nil
}

func recordQuotaHistory(path,email string,pools []*quotaPool,now int64) {
	email=strings.ToLower(strings.TrimSpace(email))
	if email=="" || len(pools)==0 {return}
	var v obj
	_ = fsatomic.ReadJSON(path,&v)
	if v==nil {v=obj{"version":1,"accounts":obj{}}}
	accounts:=jsonx.Obj(v["accounts"])
	if accounts==nil {accounts=obj{}; v["accounts"]=accounts}
	acc:=jsonx.Obj(accounts[email])
	if acc==nil {
		if len(accounts)>=32 {
			var oldest string;var at int64
			for k,a:=range accounts {
				t:=jsonx.Int(jsonx.Obj(a)["updatedAtMs"])
				if oldest=="" || t<at {oldest,at=k,t}
			}
			delete(accounts,oldest)
		}
		acc=obj{"pools":obj{}};accounts[email]=acc
	}
	data:=jsonx.Obj(acc["pools"])
	if data==nil {data=obj{};acc["pools"]=data}
	dirty:=false
	for _,p:=range pools {
		var h,w any
		var rh,rw int64
		if p.hours!=nil {h=round(p.hours.fraction*100,3);rh=jsonx.Millis(p.hours.reset)}
		if p.weekly!=nil {w=round(p.weekly.fraction*100,3);rw=jsonx.Millis(p.weekly.reset)}
		row:=jsonx.Obj(data[p.key])
		if row==nil {
			if len(data)>=8 {continue}
			row=obj{};data[p.key]=row
		}
		points:=jsonx.Arr(row["points"])
		same:=func(a,b any)bool{
			if a==nil || b==nil {return a==nil && b==nil};return math.Abs(jsonx.Num(a)-jsonx.Num(b))<.05
		}
		if len(points)>0 {
			last:=jsonx.Arr(points[len(points)-1])
			if len(last)>=3 {
				at:=jsonx.Int(last[0])
				if now<=at {continue}
				if h==nil {h=last[1]};if w==nil {w=last[2]}
				if same(last[1],h)&&same(last[2],w) && rh==jsonx.Int(row["reset5hMs"]) && rw==jsonx.Int(row["resetWeeklyMs"]) {
					if now-at<10*time.Minute.Milliseconds() {continue}
					if len(points)>1 {
						prev:=jsonx.Arr(points[len(points)-2])
						if len(prev)>=3 && same(prev[1],h)&&same(prev[2],w) && now-jsonx.Int(prev[0])<=6*time.Hour.Milliseconds() {
							last[0]=now;dirty=true;continue
						}
					}
				}
			}
		}
		points=append(points,[]any{now,h,w})
		if len(points)>1600 {points=points[len(points)-1600:]}
		row["label"],row["points"],row["reset5hMs"],row["resetWeeklyMs"]=p.label,points,rh,rw
		dirty=true
	}
	if dirty {
		acc["updatedAtMs"],v["lastHostEmail"]=now,email
		_ = fsatomic.WriteJSONIfChanged(path,v)
	}
}

const reservationFile="quota_reservation_state.json"
const historyFile="account_quota_history.json"
const maxQuotaEvents=500

func reservationRead(p paths.Paths) obj {
	var r obj
	_ = fsatomic.ReadJSON(p.File(reservationFile),&r)
	if r==nil {r=obj{"version":2,"events":[]any{},"buckets":obj{}}}
	return r
}

func reservationSignature(r obj) [32]byte {
	stamp:=r["savedAt"];delete(r,"savedAt")
	b,_:=json.Marshal(r)
	if stamp!=nil {r["savedAt"]=stamp}
	return sha256.Sum256(b)
}

func visibleReservation(st obj,used float64,now int64) (float64,int,any) {
	var sum float64
	var n int
	var expiry int64
	for _,l:=range jsonx.Arr(st["activeLeases"]) {
		lease:=jsonx.Obj(l)
		at:=max(jsonx.Int(lease["lastTouchedMs"]),jsonx.Int(lease["createdAtMs"]))+45*time.Minute.Milliseconds()
		if lease["tentative"]==true || at<=now {continue}
		pct:=jsonx.Num(lease["remainingPct"])
		if pct==0 {pct=jsonx.Num(lease["pct"])}
		if pct<=0 {continue}
		sum+=pct;n++
		if expiry==0 || at<expiry {expiry=at}
	}
	sum=min(used,sum)
	if sum<.05 {return 0,0,nil}
	return round(sum,1),n,expiry
}

func refreshReservation(p paths.Paths, scope string, pools []*quotaPool, payload []obj, now int64, observe bool) {
	r:=reservationRead(p)
	before:=reservationSignature(r)
	buckets:=jsonx.Obj(r["buckets"])
	if buckets==nil {buckets=obj{};r["buckets"]=buckets}
	events:=jsonx.Arr(r["events"])
	if events==nil {events=[]any{}}
	for i,p:=range pools {
		data:=payload[i]
		rates:=obj{"models":[]obj{}}
		for _,x:=range []struct{win,key,suffix,prefix string;w *quotaWindow;use totals}{
			{"5h","5h","5h","",p.hours,p.useHours},{"weekly","weekly","Weekly","weekly",p.weekly,p.useWeekly},
		} {
			if x.w==nil {continue}
			key:="local::"+strings.ToLower(scope)+"::"+p.key+"::"+x.key
			st:=jsonx.Obj(buckets[key])
			used:=100*(1-x.w.fraction)
			prev,ok:=jsonx.Number(st["lastOfficialUsedPct"])
			reset:=jsonx.Millis(x.w.reset)
			oldReset:=jsonx.Int(st["resetTimeMs"])
			oldCost:=jsonx.Num(st["lastCycleCostUsd"])
			if observe && scope!="" && (!ok || math.Abs(prev-used)>.005 || oldReset!=reset || math.Abs(oldCost-x.use.cost)>1e-8) {
				if st==nil {st=obj{"activeLeases":[]any{},"ratePctPerUsd":nil,"rateSamples":0,"rateWindow":[]any{}};buckets[key]=st}
				if len(buckets)>64 {
					for k:=range buckets {if k!=key {delete(buckets,k);break}}
				}
				if ok && oldReset==reset && used-prev>=.05 && used-prev<=15 &&
					x.use.cost-oldCost>=.001 && x.use.unpriced==0 && jsonx.Int(st["lastUnpricedCalls"])==0 {
					rate:=(used-prev)/(x.use.cost-oldCost)
					if rate>.01 && rate<2000 {
						samples:=append(jsonx.Arr(st["rateWindow"]),rate)
						if len(samples)>20 {samples=samples[len(samples)-20:]}
						ordered:=make([]float64,len(samples))
						for i,v:=range samples {ordered[i]=jsonx.Num(v)}
						slices.Sort(ordered)
						center:=(len(ordered)-1)/2
						median:=(ordered[center]+ordered[len(ordered)/2])/2
						st["rateWindow"],st["ratePctPerUsd"],st["rateSamples"]=samples,median,jsonx.Int(st["rateSamples"])+1
					}
				}
				st["lastOfficialUsedPct"],st["lastCycleCostUsd"],st["resetTimeMs"],st["lastQuotaTs"]=used,x.use.cost,reset,now
				st["lastCycleCalls"],st["lastUnpricedCalls"]=x.use.calls,x.use.unpriced
				if !ok || math.Abs(prev-used)>.005 {
					events=append(events,obj{"ts":jsonx.ISO(time.UnixMilli(now)),"pool":p.key,"win":x.win,"kind":"observe","usedPct":used,"cycleCostUsd":x.use.cost})
				}
			}
			n,leases,expiry:=visibleReservation(st,used,now)
			external,safety:=0.0,0.0
			if oldReset==reset {
				external=min(max(0,used-n),max(0,jsonx.Num(st["externalUsedPct"])))
				safety=min(max(0,used-n-external),max(0,jsonx.Num(st["safetyReviewUsedPct"])))
			}
			if x.prefix=="" {data["reservedPct"],data["reservedLeaseCount"],data["reservedExpiresAtMs"]=n,leases,expiry} else {
				data["weeklyReservedPct"],data["weeklyReservedLeaseCount"],data["weeklyReservedExpiresAtMs"]=n,leases,expiry
			}
			if x.prefix=="" {data["externalUsedPct"],data["safetyReviewUsedPct"]=external,safety} else {
				data["weeklyExternalUsedPct"],data["weeklySafetyReviewUsedPct"]=external,safety
			}
			rate:=jsonx.Num(st["ratePctPerUsd"]);var eqUSD,eqTokens any
			if rate>0 {
				eqUSD=100/rate
				if x.use.cost>0 {eqTokens=round(100/rate*float64(x.use.tokens())/x.use.cost,0)}
			}
			rates["rate"+x.suffix+"PctPerUsd"],rates["eqFull"+x.suffix+"Usd"],rates["eqFull"+x.suffix+"Tokens"]=st["ratePctPerUsd"],eqUSD,eqTokens
			rates["samples"+x.suffix],rates["source"+x.suffix],rates["isPreliminary"+x.suffix]=jsonx.Int(st["rateSamples"]),"local",jsonx.Int(st["rateSamples"])<3
		}
		if len(rates)>1 {data["rateEstimate"]=rates}
	}
	if observe {
		if len(events)>maxQuotaEvents {events=events[len(events)-maxQuotaEvents:]}
		r["events"]=events
		if reservationSignature(r)!=before {r["savedAt"]=jsonx.ISO(time.UnixMilli(now));_ = fsatomic.WriteJSON(p.File(reservationFile),r)}
	}
}

func QuotaLog(p paths.Paths) obj {
	now:=time.Now()
	r:=reservationRead(p)
	rows:=[]obj{}
	for k,v:=range jsonx.Obj(r["buckets"]) {
		st:=jsonx.Obj(v);bits:=strings.Split(k,"::")
		pool,win:=k,"";if len(bits)>=4 {pool,win=bits[2],bits[3]}
		used:=jsonx.Num(st["lastOfficialUsedPct"])
		n,leases,_:=visibleReservation(st,used,now.UnixMilli())
		rows=append(rows,obj{"pool":pool,"win":win,"usedPct":round(used,3),"cycleCostUsd":round(jsonx.Num(st["lastCycleCostUsd"]),4),
			"ratePctPerUsd":st["ratePctPerUsd"],"rateSamples":jsonx.Int(st["rateSamples"]),"reservedPct":n,"leases":leases})
	}
	slices.SortFunc(rows,func(a,b obj)int{return cmp.Compare(jsonx.Str(a["pool"])+jsonx.Str(a["win"]),jsonx.Str(b["pool"])+jsonx.Str(b["win"]))})
	events:=jsonx.Arr(r["events"]);if events==nil {events=[]any{}}
	return obj{"ok":true,"generatedAt":jsonx.ISO(now),"count":len(events),"maxEntries":maxQuotaEvents,"buckets":rows,"events":events}
}
