// Package telemetry builds the panel contract from the trajectory ledger and host RPCs.
package telemetry

import (
	"cmp"
	"math"
	"regexp"
	"slices"
	"strings"

	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/ledger"
	"usage-monitor/internal/settings"
)

type obj = jsonx.Object

type model struct {
	id, short, label, family, upstream string
	price settings.Price
	priced bool
}

type identity struct { key, response, display, provider string }

type resolver struct {
	catalog *settings.Catalog
	config map[string]obj
	memo map[identity]model
}

func newResolver(c *settings.Catalog,configs []any) *resolver {
	r:=&resolver{c,make(map[string]obj),make(map[identity]model)}
	for _,v:=range configs {
		cfg:=jsonx.Obj(v)
		if k:=jsonx.First(jsonx.Obj(cfg["modelOrAlias"])["model"],cfg["model"]);k!="" {r.config[strings.ToLower(k)]=cfg}
	}
	return r
}

var modelVersion=regexp.MustCompile(`-[0-9]{8}$`)

func tidyModel(s string) string {
	s=strings.ToLower(strings.TrimSpace(s))
	if i:=strings.LastIndexByte(s,'/');i>=0 {s=s[i+1:]}
	switch s {
	case "unknown","model_unknown","model_unspecified","0": return ""
	case "model_google_gemini_for_google_2_5_pro":return "gemini-2.5-pro"
	case "model_openai_gpt_oss_120b_medium":return "gpt-oss-120b"
	case "model_claude_4_sonnet","model_claude_4_sonnet_thinking":return "claude-sonnet-4"
	case "model_claude_4_opus","model_claude_4_opus_thinking":return "claude-opus-4"
	case "model_claude_4_5_sonnet","model_claude_4_5_sonnet_thinking":return "claude-sonnet-4-5"
	case "model_claude_4_5_haiku","model_claude_4_5_haiku_thinking":return "claude-haiku-4-5"
	}
	if k,ok:=strings.CutPrefix(s,"model_google_gemini_");ok {
		k=strings.TrimSuffix(strings.TrimSuffix(k,"_tools"),"_thinking")
		k=strings.Replace(strings.ReplaceAll(k,"_","-"),"2-5","2.5",1)
		return "gemini-"+k
	}
	return s
}

func (r *resolver) Model(s ledger.Step) model {
	key:=identity{s.Model,s.ResponseModel,s.Display,s.Provider}
	if m,ok:=r.memo[key];ok {return m}
	raw:=tidyModel(s.Model)
	cfg:=r.config[strings.ToLower(s.Model)]
	id:=tidyModel(jsonx.Str(cfg["modelId"]))
	if id=="" {id=r.catalog.Aliases[raw]}
	if id=="" {id=raw}
	resp:=tidyModel(s.ResponseModel)
	label:=jsonx.First(s.Display,cfg["label"])
	upstream:=jsonx.First(s.ResponseModel,id,raw)
	price,ok:=r.catalog.Prices[id]
	if !ok && resp!="" {
		// A response model may identify a placeholder, or expose an exact
		// dated upstream ID while pricing is listed under its stable alias.
		for _,candidate:=range []string{resp,modelVersion.ReplaceAllString(resp,"")} {
			if p,found:=r.catalog.Prices[candidate];found {id,price,ok=candidate,p,true;break}
		}
	}
	if id=="" {id=resp}
	if id=="" {id="unknown"}
	if label=="" {label=id}
	primary:=jsonx.First(price.Short,label)
	family:=price.Family
	if family=="" {
		d:=strings.ToLower(id+" "+label+" "+s.Provider)
		switch {
		case strings.Contains(d,"gemini") || strings.Contains(d,"google"): family="Gemini"
		case strings.Contains(d,"claude") || strings.Contains(d,"anthropic"): family="Claude"
		case strings.Contains(d,"gpt") || strings.Contains(d,"openai"):family="GPT"
		default:family="Other"
		}
	}
	m:=model{id,primary,label,family,upstream,price,ok}
	if len(r.memo)<768 {r.memo[key]=m}
	return m
}

type cost struct { input,cache,output,saved float64; known bool }

func costOf(s ledger.Step,m model) cost {
	if !m.priced {return cost{}}
	r:=m.price.At(s.Created)
	out:=r.Output
	if s.Has(ledger.ImageGen) && r.ImageOutput>0 {out=r.ImageOutput}
	fresh,cached,output:=float64(max(0,s.Input))/1e6,float64(max(0,s.Cached))/1e6,float64(max(0,s.Output))/1e6
	return cost{fresh*r.Input,cached*r.Cache,output*out,cached*max(0,r.Input-r.Cache),true}
}

func (c cost) total() float64 {return c.input+c.cache+c.output}
func (c cost) value(n float64) any {if !c.known{return nil};return roundFixed(n,10000)}

// Compare to the decimal midpoint without rounding the scaled value first,
// as Number.toFixed does. math.Round(v*scale) can round a near tie twice.
func roundFixed(v,scale float64) float64 {
	whole:=math.Floor(v*scale)
	if math.FMA(v,scale,-(whole+.5))>=0 {whole++}
	return whole/scale
}

func roundSessionCost(v float64) float64 {
	if v<=0 {return 0}
	if v<.01 {return roundFixed(v,10000)}
	return roundFixed(v,100)
}

func cacheHit(input,cached int64) any {
	if input+cached<=0{return nil}
	return round(float64(cached)*100/float64(input+cached),1)
}

func round(v float64,d int) float64 {p:=math.Pow10(d);return math.Round(v*p)/p}

func validTTFT(s ledger.Step) bool {
	return s.Measurement==ledger.MeasurementVersion && s.Has(ledger.Complete) && !s.Has(ledger.Compaction|ledger.ImageGen) &&
		s.TTFT!=nil && s.Duration!=nil && *s.TTFT>=0 && *s.TTFT<=*s.Duration+.01
}

func stepTTFT(s ledger.Step) any {
	if s.TTFT!=nil && *s.TTFT>=0 {return *s.TTFT}
	return nil
}

func validSpeed(s ledger.Step) bool {
	return s.Measurement==ledger.MeasurementVersion && s.Has(ledger.Complete) && s.TPS!=nil && s.Duration!=nil && *s.Duration>=.5
}

func stepSpeed(s ledger.Step) any {
	if validSpeed(s) {return roundFixed(*s.TPS,10)}
	return nil
}

type totals struct {
	calls, unpriced int
	input,cached,output,thinking,response int64
	cost,saved float64
}

func (a *totals) add(s ledger.Step,c cost) {
	a.calls++;a.input+=s.Input;a.cached+=s.Cached;a.output+=s.Output;a.thinking+=s.Thinking;a.response+=s.Response
	if c.known {a.cost+=c.total();a.saved+=c.saved} else {a.unpriced++}
}

func (a totals) tokens() int64 {return a.input+a.cached+a.output}

func (a totals) object() obj {
	return obj{"calls":a.calls,"inputTokens":a.input,"cacheReadTokens":a.cached,"outputTokens":a.output,
		"thinkingTokens":a.thinking,"responseTokens":a.response,"totalTokens":a.tokens(),"costUsd":a.cost,"unpricedCalls":a.unpriced}
}

func (a totals) consumption(conversations int) obj {
	v:=a.object()
	v["conversationsCount"],v["savedCostUsd"],v["cacheHitPct"]=conversations,a.saved,cacheHit(a.input,a.cached)
	return v
}

type measurement struct {
	speedTokens int64
	seconds,ttft float64
	samples,ttfts,excluded int
	reasons map[string]int
	anomalySteps,anomalyCount,danger int
	delay float64
	kinds map[string]int
}

func (a *measurement) add(s ledger.Step) {
	if !s.Has(ledger.Compaction|ledger.ImageGen) {
		if s.Has(ledger.SpeedEligible) && validSpeed(s) {
			a.samples++;a.speedTokens+=s.Output;a.seconds+=*s.Duration
		} else {
			a.excluded++
			k:=s.Reason
			if s.Measurement!=ledger.MeasurementVersion {k="legacy_cache"}
			if k=="" {k="incomplete_or_invalid_timing"}
			if a.reasons==nil {a.reasons=make(map[string]int)}
			a.reasons[k]++
		}
		if validTTFT(s) {a.ttfts++;a.ttft+=*s.TTFT}
	}
	if n:=int(jsonx.Int(s.Anomaly["count"]));n>0 {
		a.anomalySteps++;a.anomalyCount+=n;a.danger+=int(jsonx.Int(s.Anomaly["dangerCount"]));a.delay+=jsonx.Num(s.Anomaly["totalDelaySec"])
		if a.kinds==nil {a.kinds=make(map[string]int)}
		for k,v:=range jsonx.Obj(s.Anomaly["byKind"]) {a.kinds[k]+=int(jsonx.Int(v))}
	}
}

func (a measurement) avgTPS() any {if a.seconds<=0{return nil};return roundFixed(float64(a.speedTokens)/a.seconds,10)}
func (a measurement) avgTTFT() any {if a.ttfts==0{return nil};return a.ttft/float64(a.ttfts)}

func (a measurement) speed() obj {
	reasons:=a.reasons;if reasons==nil {reasons=map[string]int{}}
	var avg any
	if a.seconds>0 {avg=float64(a.speedTokens)/a.seconds}
	return obj{"tokens":a.speedTokens,"seconds":a.seconds,"sampleCount":a.samples,"excludedCount":a.excluded,"excludedReasons":reasons,"avgTokPerSec":avg}
}

type modelSummary struct {
	model
	totals
	measurement
	upstreamModels []string
}

type modelRows map[string]*modelSummary

func (r modelRows) add(s ledger.Step,m model,c cost) {
	v:=r[m.id]
	if v==nil {
		if len(r)>=256 {return}
		v=&modelSummary{model:m,upstreamModels:[]string{}}
		r[m.id]=v
	}
	v.totals.add(s,c);v.measurement.add(s)
	if m.upstream!="" && len(v.upstreamModels)<16 && !slices.Contains(v.upstreamModels,m.upstream) {v.upstreamModels=append(v.upstreamModels,m.upstream)}
}

func (r modelRows) objects() []obj {
	ordered:=make([]*modelSummary,0,len(r));for _,v:=range r {ordered=append(ordered,v)}
	slices.SortFunc(ordered,func(a,b *modelSummary)int{
		if n:=cmp.Compare(b.tokens(),a.tokens());n!=0{return n};return cmp.Compare(a.id,b.id)
	})
	out:=make([]obj,0,len(r))
	for _,v:=range ordered {
		x:=v.object()
		x["modelKey"],x["label"],x["shortName"],x["family"],x["upstreamName"],x["upstreamModels"]=v.id,v.label,v.short,v.family,v.upstream,v.upstreamModels
		x["cacheHitPct"],x["avgTtftSec"],x["ttftSampleCount"],x["avgTokPerSec"],x["speedSummary"]=cacheHit(v.input,v.cached),v.avgTTFT(),v.ttfts,v.avgTPS(),v.speed()
		k:=v.kinds;if k==nil {k=map[string]int{}}
		x["anomalySteps"],x["anomalyCount"],x["anomalyDangerCount"],x["anomalyTotalDelaySec"],x["anomalyByKind"]=v.anomalySteps,v.anomalyCount,v.danger,v.delay,k
		out=append(out,x)
	}
	return out
}

var channels=[]string{"userInputTokens","assistantTokens","toolResultsTokens","subagentTokens","checkpointTokens",
	"systemToolsTokens","mcpToolsTokens","skillsTokens","systemPromptTokens","userRulesTokens"}

func contextValue(s,prior ledger.Step, cfg settings.Values) obj {
	d:=s.Detail
	breakdown:=jsonx.Obj(d["contextBreakdown"])
	if breakdown==nil {breakdown=jsonx.Obj(prior.Detail["contextBreakdown"])}
	raw:=[10]int64{}
	for i,k:=range channels {raw[i]=max(0,jsonx.Int(breakdown[k]))}
	var msg int64
	for _,n:=range raw[:5] {msg+=n}
	if reported:=jsonx.Int(breakdown["messagesTokens"]);reported>msg {raw[0]+=reported-msg}
	prompt:=max(0,s.Input+s.Cached)
	output:=max(0,s.Output)
	var used int64
	if s.Has(ledger.Compaction) {
		if jsonx.Obj(d["contextBreakdown"])==nil {
			clear(raw[:5])
			raw[4]=max(s.Response,output)
		}
		for _,n:=range raw {used+=n}
	} else {
		var sum,assigned int64
		rem:=[10]float64{}
		for _,n:=range raw {sum+=n}
		if sum>0 && prompt>0 {
			for i,n:=range raw {
				est:=float64(n)*float64(prompt)/float64(sum)
				raw[i]=int64(est)
				assigned+=raw[i]
				rem[i]=est-float64(raw[i])
			}
			for i:=int64(0);i<min(int64(len(raw)),prompt-assigned);i++ {
				at:=slices.Index(rem[:],slices.Max(rem[:]))
				raw[at]++
				rem[at]=-1
			}
			used=prompt+output
		} else {used=max(prompt+output,sum,jsonx.Int(d["estimatedContextTokens"]),jsonx.Int(d["estimatedTokensUsed"]),jsonx.Int(d["contextTokens"]))}
		raw[1]+=output
	}
	limit:=max(jsonx.Int(d["contextLimitTokens"]),jsonx.Int(d["reportedContextLimitTokens"]),jsonx.Int(d["maxContextTokens"]),jsonx.Int(d["maxContextBudgetTokens"]))
	if limit==0 {limit=max(jsonx.Int(prior.Detail["reportedContextLimitTokens"]),jsonx.Int(prior.Detail["maxContextTokens"]))}
	compactLimit:=max(jsonx.Int(d["compactionLimitTokens"]),limit)
	if cfg["contextWindowRiskAccepted"]==true && cfg["contextWindowMainEnabled"]==true {
		windows:=jsonx.Obj(cfg["modelContextWindows"])
		n:=jsonx.Int(windows[s.Model])
		if n==0 && s.ResponseModel!="" {n=jsonx.Int(windows["model:"+tidyModel(s.ResponseModel)])}
		if n>0 {compactLimit=n}
	}
	compactUsed:=max(jsonx.Int(d["compactionUsedTokens"]),used)
	if limit<=0 && used>0 {limit=256000}
	if compactLimit<=0 {compactLimit=limit}
	pct:=func(x,y int64)any{if y<=0{return nil};return round(min(100,float64(x)*100/float64(y)),1)}
	context:=obj{"totalTokens":used,"limitTokens":limit,"usedPct":pct(used,limit),
		"compactionUsedTokens":compactUsed,"compactionLimitTokens":compactLimit,"compactionUsedPct":pct(compactUsed,compactLimit),
		"messagesTokens":raw[0]+raw[1]+raw[2]+raw[3]+raw[4],"cachedTokens":s.Cached,"freshInputTokens":s.Input,
		"thinkingTokens":s.Thinking,"responseTokens":s.Response}
	for i,k:=range channels {context[k]=raw[i]}
	return context
}

type sessionMetrics struct {
	totals
	measurement
	models modelRows
	latest,previous ledger.Step
	contextStep ledger.Step
	lastTTFT any
	lastTTFTAt int64
	latestAnomaly obj
	latestModel model
	cost cost
	count int
}

func newMetrics() sessionMetrics {return sessionMetrics{models:make(modelRows)}}

func (a *sessionMetrics) add(s ledger.Step,m model,c cost) {
	a.count++
	a.totals.add(s,c)
	a.measurement.add(s);a.models.add(s,m,c)
	if ttft:=stepTTFT(s);ttft!=nil && s.Created>=a.lastTTFTAt {a.lastTTFT,a.lastTTFTAt=ttft,s.Created}
	if jsonx.Int(s.Anomaly["count"])>0 {a.latestAnomaly=s.Anomaly}
	if jsonx.Obj(s.Detail["contextBreakdown"])!=nil && s.Created>=a.previous.Created {a.previous=s}
	if !s.Has(ledger.ImageGen) && s.Created>=a.contextStep.Created && (s.Input+s.Cached+s.Output>0 || s.Has(ledger.Compaction)) {a.contextStep=s}
	if a.count==1 || s.Created>a.latest.Created || s.Created==a.latest.Created && s.Index>=a.latest.Index {
		a.latest,a.latestModel,a.cost=s,m,c
	}
}

func (a sessionMetrics) object(cfg settings.Values) obj {
	s,m:=a.latest,a.latestModel
	ctx:=contextValue(a.contextStep,a.previous,cfg)
	var reason any
	if s.Reason!="" {reason=s.Reason}
	return obj{"stepCount":a.count,"latestTokPerSec":stepSpeed(s),"latestTtftSec":stepTTFT(s),"lastKnownTtftSec":a.lastTTFT,
		"latestSpeedReason":reason,"avgTokPerSec":a.avgTPS(),"speedSummary":a.speed(),"ttftSummary":obj{"sampleCount":a.ttfts,"avgSec":a.avgTTFT()},
		"latestStepCostUsd":a.cost.value(a.cost.total()),"sessionCostUsd":roundSessionCost(a.totals.cost),"sessionUnpricedCalls":a.unpriced,
		"inputTokens":a.input,"cacheReadTokens":a.cached,"outputTokens":a.output,"totalTokens":a.tokens(),
		"latestPromptTokens":s.Input+s.Cached,"latestCacheHitPct":cacheHit(s.Input,s.Cached),"sessionCacheHitPct":cacheHit(a.input,a.cached),
		"hasKnownModel":m.id!="" && m.id!="unknown","activeBaseModelShort":m.short,"activeBaseModelLabel":m.label,
		"activeModelShort":m.short,"activeModelLabel":m.label,"activeModelUpstream":m.upstream,
		"context":ctx,"modelBreakdown":a.models.objects(),"latestAnomaly":a.latestAnomaly}
}

func Summarize(steps []ledger.Step,catalog *settings.Catalog,cfg settings.Values) jsonx.Object {
	r:=newResolver(catalog,nil);m:=newMetrics()
	for _,s:=range steps {model:=r.Model(s);m.add(s,model,costOf(s,model))}
	return m.object(cfg)
}
