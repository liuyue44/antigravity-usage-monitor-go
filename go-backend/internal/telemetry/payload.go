package telemetry

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"usage-monitor/internal/fsatomic"
	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/ledger"
	"usage-monitor/internal/settings"
)

func modelHint(id,label string) ledger.Step {return ledger.Step{Model:id,Display:label}}

func agentKind(c ledger.Summary,main bool) string {
	if main {return "main"}
	if c.AgentKind!="" {return c.AgentKind}
	if c.ParentID!="" || c.RootID!="" {return "subagent"}
	return "subagent"
}

func activity(c ledger.Summary) obj {
	phase:="idle"
	if c.Running() {phase="generating"}
	if c.BackgroundTaskOnly {phase="tool"}
	if c.Status=="waiting" {phase="waiting"}
	started:=c.ActivityStarted
	if started==0 {started=c.Modified}
	out:=obj{"phase":phase,"toolName":c.ActivityTool,"actionKey":"","waitingApproval":phase=="waiting","detailKey":"",
		"label":"","detail":c.ActivityDetail,"stepProgress":"","startedAtMs":started,"signature":c.ID+":"+phase+":"+c.ActivityTool+":"+c.ActivityDetail}
	if c.TaskSteps!=nil {out["taskSteps"]=cloneObject(c.TaskSteps)}
	return out
}

func agentIdentity(c ledger.Summary,ordinal int,main bool) obj {
	kind:=agentKind(c,main)
	n:=c.Ordinal
	if !main && n<=0 {n=ordinal}
	badge,label:="Main","Main"
	if !main {
		prefix:="S"; if kind=="swarm" {prefix="W"}; if kind=="side_question" {prefix="Q"}
		badge=prefix+strconv.Itoa(n);label=jsonx.First(c.AgentName,badge)
	}
	id:=c.ID
	if main {id="main"}
	a:=activity(c)
	a["agentId"],a["agentKind"],a["agentOrdinal"],a["agentBadge"],a["agentShortLabel"],a["agentRole"],a["agentIndex"],a["isMain"],a["parallelCount"]=id,kind,n,badge,label,c.AgentName,ordinal,main,0
	return obj{"agentId":id,"cascadeId":c.ID,"isMain":main,"agentKind":kind,"agentOrdinal":n,"customRole":c.AgentName,
		"index":ordinal,"shortLabel":label,"badgeText":badge,"role":c.AgentName,"typeName":kind,
		"isRunning":c.Running()||c.Status=="waiting","status":jsonx.First(c.Status,"CASCADE_RUN_STATUS_IDLE"),
		"liveActivity":a,"lastModifiedMs":c.Modified,"isBackgroundTaskOnly":c.BackgroundTaskOnly}
}

// The panel shows at most 180 UTF-16 code units, including the ellipsis.
// Older Go ledger rows can still carry the unabridged prompt.
func turnExcerpt(prompt string) string {
	prompt=strings.TrimSpace(prompt)
	if len(prompt)<=180 {return prompt}
	units,end:=0,0
	for i,r:=range prompt {
		if units<=179 {end=i}
		units++
		if r>0xffff {units++}
		if units>180 {return prompt[:end]+"…"}
	}
	return prompt
}

func displayStep(s ledger.Step,m model,c cost,a,rootTurn obj,display bool) obj {
	v:=obj{}
	if !display {maps.Copy(v,s.Detail)}
	v["stepIndex"],v["createdAtMs"],v["isCompactionStep"],v["isImageGenStep"]=s.Index,s.Created,s.Has(ledger.Compaction),s.Has(ledger.ImageGen)
	if s.Has(ledger.Reverted) {v["isReverted"]=true}
	v["modelKey"],v["modelShort"],v["modelLabel"],v["modelUpstream"],v["responseModel"],v["modelSource"]=s.Model,m.short,m.label,m.upstream,s.ResponseModel,s.ModelSource
	v["tokPerSec"],v["ttftSec"],v["totalDurationSec"],v["nativeStreamSec"],v["thinkingDurationSec"]=stepSpeed(s),stepTTFT(s),s.Duration,s.Detail["nativeStreamSec"],s.Detail["thinkingDurationSec"]
	v["hasToolCalls"],v["selectedSpeedReason"]=s.Has(ledger.ToolCalls),nil
	if s.Reason!="" {v["selectedSpeedReason"]=s.Reason}
	if s.Anomaly!=nil {v["anomaly"]=s.Anomaly;v["anomalySig"]=strconv.FormatInt(jsonx.Int(s.Anomaly["count"]),10)+":"+jsonx.Str(s.Anomaly["primaryKind"])}
	estimate:=jsonx.Int(s.Detail["contextTokens"])
	if estimate<=0 && !s.Has(ledger.Compaction) {estimate=s.Input+s.Cached+s.Output}
	if estimate<=0 {estimate=max(jsonx.Int(s.Detail["estimatedContextTokens"]),jsonx.Int(s.Detail["estimatedTokensUsed"]))}
	v["contextTokens"],v["inputTokens"],v["cacheReadTokens"],v["outputTokens"],v["thinkingTokens"],v["responseTokens"]=estimate,s.Input,s.Cached,s.Output,s.Thinking,s.Response
	v["cacheHitPct"],v["costUsd"],v["inCostUsd"],v["cacheCostUsd"],v["outCostUsd"]=cacheHit(s.Input,s.Cached),c.value(c.total()),c.value(c.input),c.value(c.cache),c.value(c.output)
	v["agentId"],v["agentCascadeId"],v["agentKind"],v["agentOrdinal"]=a["agentId"],a["cascadeId"],a["agentKind"],a["agentOrdinal"]
	v["agentCustomRole"],v["agentLabel"],v["agentBadge"],v["agentRole"],v["agentIndex"]=a["customRole"],a["shortLabel"],a["badgeText"],a["role"],a["index"]
	v["isSubagent"],v["isSideQuestion"]=a["isMain"]!=true,a["agentKind"]=="side_question"
	if v["isSideQuestion"]==true {v["sideIndex"]=a["agentOrdinal"]}
	v["turnIndex"]=nil
	if turn:=jsonx.Int(s.Detail["turnIndex"]);turn>0 {v["turnIndex"]=turn}
	for _,k:=range []string{"isTurnStart","isLatestTurn","turnHasMedia","turnMediaOnly"} {v[k]=jsonx.Bool(s.Detail[k])}
	v["turnPrompt"],v["turnPromptClean"]=turnExcerpt(jsonx.Str(s.Detail["turnPrompt"])),turnExcerpt(jsonx.First(s.Detail["turnPromptClean"],s.Detail["turnPrompt"]))
	if rootTurn==nil {rootTurn=v}
	for _,pair:=range [][2]string{{"rootTurnIndex","turnIndex"},{"isRootTurnStart","isTurnStart"},{"isRootLatestTurn","isLatestTurn"},
		{"rootTurnPrompt","turnPrompt"},{"rootTurnPromptClean","turnPromptClean"},{"rootTurnHasMedia","turnHasMedia"},{"rootTurnMediaOnly","turnMediaOnly"}} {
		v[pair[0]]=rootTurn[pair[1]]
	}
	return v
}

func (b *Builder) activeConversation(ctx context.Context,index map[string]ledger.Summary,roots map[string]string,id string,
	r *resolver,cfg settings.Values,includeSteps,display bool) (obj,model,error) {
	ids:=[]string{id}
	var members []string
	swarm,sides,normal:=0,0,0
	for k,root:=range roots {
		if k!=id && root==id && !index[k].Archived {
			members=append(members,k)
			switch agentKind(index[k],false) {case "swarm","swarm_worker":swarm++;case "side_question":sides++;default:normal++}
		}
	}
	slices.SortFunc(members,func(a,b string)int{
		if n:=cmp.Compare(index[a].Created,index[b].Created);n!=0 {return n};return cmp.Compare(a,b)
	})
	ids=append(ids,members...)
	aggregate:=newMetrics()
	agents:=make([]obj,0,len(ids))
	var mainRecent []obj
	var rootTurns []obj
	var selected obj
	runningAny:=false
	var newest int64
	for i,k:=range ids {
		c:=index[k]
		agent:=agentIdentity(c,i,i==0)
		m:=newMetrics()
		recent:=make([]obj,0)
		// Scan accounting rows without retaining them. Only the requested UI
		// view keeps a bounded tail of display rows.
		keep:=min(512,max(16,1500/len(ids)))
		if i!=0 {keep=min(192,keep)}
		if k!="" {
			tail:=16
			if includeSteps {tail=keep}
			err:=b.store.WalkTailDetails(ctx,c.ID,tail,func(_ string,s ledger.Step){
				x:=r.Model(s);p:=costOf(s,x);m.add(s,x,p)
				if len(ids)>1 {aggregate.add(s,x,p)}
				if !includeSteps || s.Detail==nil {return}
				var turn obj
				if i>0 && len(rootTurns)>0 {
					at:=s.Created
					j:=len(rootTurns)-1
					for j>0 && at<jsonx.Int(rootTurns[j]["createdAtMs"]) {j--}
					turn=rootTurns[j]
				}
				v:=displayStep(s,x,p,agent,turn,display)
				recent=append(recent,v)
				if len(recent)>=keep*2 {copy(recent,recent[keep:]);clear(recent[keep:]);recent=recent[:keep]}
			})
			if err!=nil {return nil,model{},err}
		}
		if len(recent)>keep {recent=recent[len(recent)-keep:]}
		slices.SortStableFunc(recent,func(a,b obj)int{
			if n:=cmp.Compare(jsonx.Int(b["createdAtMs"]),jsonx.Int(a["createdAtMs"]));n!=0 {return n}
			return cmp.Compare(jsonx.Int(b["stepIndex"]),jsonx.Int(a["stepIndex"]))
		})
		maps.Copy(agent,m.object(cfg))
		if i==0 {
			mainRecent=recent
			for j:=len(recent)-1;j>=0;j-- {if recent[j]["isTurnStart"]==true {rootTurns=append(rootTurns,recent[j])}}
		} else if includeSteps {agent["recentSteps"]=recent}
		if len(ids)==1 {aggregate=m}
		agents=append(agents,agent)
		running:=agent["isRunning"]==true
		runningAny=runningAny||running
		if selected==nil || running && (selected["isRunning"]!=true || c.Modified>=newest) {
			selected,newest=agent,c.Modified
		}
	}
	main:=agents[0]
	root:=index[id]
	full:=maps.Clone(main)
	merged:=agentIdentity(root,0,true)
	maps.Copy(merged,aggregate.object(cfg))
	for _,pair:=range [][2]string{{"activeAgentId","agentId"},{"activeAgentKind","agentKind"},{"activeAgentOrdinal","agentOrdinal"},
		{"activeAgentShortLabel","shortLabel"},{"activeAgentBadge","badgeText"},{"activeAgentRole","role"},{"liveActivity","liveActivity"}} {
		merged[pair[0]]=selected[pair[1]]
	}
	if cfg["contextAgentMode"]!="auto" {merged["context"]=main["context"]} else {merged["context"]=selected["context"]}
	merged["isRunning"]=runningAny
	full["isRunning"]=runningAny
	if runningAny {full["liveActivity"]=selected["liveActivity"]}
	full["title"],full["hasSubagents"],full["subagentCount"],full["swarmCount"],full["normalSubagentCount"],full["sideQuestionCount"]=root.Title,len(members)>0,len(members),swarm,normal,sides
	full["totalStepsAllAgents"],full["agents"],full["aggregated"]=aggregate.count,agents,merged
	if includeSteps {full["recentSteps"]=mainRecent}
	return full,aggregate.latestModel,nil
}

func conversationCards(index map[string]ledger.Summary,roots map[string]string,active string,family obj) ([]obj,[]obj) {
	cards,running:=[]obj{},[]obj{}
	children:=make(map[string][]ledger.Summary)
	for k,root:=range roots {if k!=root && !index[k].Archived {children[root]=append(children[root],index[k])}}
	for _,id:=range recent(index,roots,false) {
		c:=index[id]
		status:=jsonx.First(c.Status,"CASCADE_RUN_STATUS_IDLE")
		stepCount,total:=c.Count,c.Count
		subs,memberIDs:=[]obj{},[]string{}
		nRun,nSwarm,nRunSwarm,nSides:=0,0,0,0
		for _,m:=range children[id] {
			total+=m.Count
			memberIDs=append(memberIDs,m.ID)
			kind:=agentKind(m,false)
			isSwarm:=kind=="swarm" || kind=="swarm_worker"
			if isSwarm {nSwarm++};if kind=="side_question" {nSides++}
			if m.Running() || m.Status=="waiting" {
				nRun++;if isSwarm {nRunSwarm++}
			}
			s:=agentIdentity(m,len(subs)+1,false)
			s["title"],s["stepCount"]=m.Title,m.Count
			subs=append(subs,s)
		}
		name,workspace:=workspaceLabel(c.Workspace)
		isRunning:=c.Running() || c.Status=="waiting" || nRun>0
		card:=obj{"cascadeId":c.ID,"title":jsonx.First(c.Title,c.ID),"workspaceName":name,"workspacePath":workspace,
			"stepCount":stepCount,"totalStepCount":total,"subagentCount":len(subs),"swarmCount":nSwarm,
			"normalSubagentCount":len(subs)-nSwarm-nSides,"sideQuestionCount":nSides,
			"runningSubagentCount":nRun,"memberCascadeIds":memberIDs,"isRunning":isRunning,"status":status,
			"lastModifiedTime":jsonx.ISO(time.UnixMilli(c.Modified)),"lastModifiedMs":c.Modified,
			"modelShort":"","modelUpstream":"","latestTokPerSec":nil,"contextUsedPct":nil,"sessionCostUsd":nil,"sessionUnpricedCalls":0}
		if id==active {
			a:=jsonx.Obj(family["aggregated"])
			card["modelShort"],card["modelUpstream"],card["latestTokPerSec"]=a["activeModelShort"],a["activeModelUpstream"],a["latestTokPerSec"]
			card["contextUsedPct"],card["sessionCostUsd"],card["sessionUnpricedCalls"]=jsonx.Obj(a["context"])["usedPct"],a["sessionCostUsd"],a["sessionUnpricedCalls"]
		}
		cards=append(cards,card)
		if !isRunning {continue}
		row:=maps.Clone(card)
		row["isCurrentSelected"],row["isMainRunning"],row["mainActivity"],row["runningSwarmCount"],row["subagents"]=id==active,c.Running(),activity(c),nRunSwarm,subs
		row["isBackgroundTaskOnly"]=c.BackgroundTaskOnly
		running=append(running,row)
	}
	return cards,running
}

func (b *Builder) configs() []any {
	for _,v:=range []any{jsonx.Obj(b.live.user["cascadeModelConfigData"])["clientModelConfigs"],b.live.contextModels["clientModelConfigs"]} {
		if a:=jsonx.Arr(v);len(a)>0 {return a}
	}
	return nil
}

func (b *Builder) account(count int) obj {
	u:=b.live.user
	name,email:=jsonx.Str(u["name"]),jsonx.Str(u["email"])
	status:="unknown"
	if name!=""||email!="" {status="signedIn"} else if u!=nil && u["userTier"]==nil && u["planStatus"]==nil {status="signedOut"}
	t:=jsonx.Obj(u["userTier"])
	plan:=jsonx.Obj(u["planStatus"])
	planInfo:=jsonx.Obj(plan["planInfo"])
	planName:=strings.TrimSpace(jsonx.Str(planInfo["planName"]))
	tierName:=strings.TrimSpace(jsonx.Str(t["name"]))
	tierID:=strings.TrimSpace(jsonx.Str(t["id"]))
	tierText:=strings.ToLower(tierID+" "+tierName+" "+jsonx.Str(t["description"]))
	tid:=strings.ToLower(tierID)
	mult:=""
	if strings.Contains(tierText,"5x")||strings.Contains(tierText,"ultra-lite")||strings.Contains(tierText,"ultralite") {mult="5x"} else if
		strings.Contains(tierText,"20x") || strings.HasPrefix(tid,"g1-ultra") && strings.HasSuffix(tid,"-tier") {mult="20x"}
	if tierName=="" {
		switch {
		case strings.Contains(tid,"ultra"):tierName="Google AI Ultra"
		case strings.Contains(tid,"pro"):tierName="Google AI Pro"
		case strings.Contains(tid,"free")||strings.Contains(tid,"standard"):tierName="Google AI Free"
		default:tierName="Google AI"
		}
	}
	if strings.Contains(strings.ToLower(tierName),"ultra") || strings.Contains(tid,"ultra") {
		if mult!="" {planName=mult} else if planName=="" || strings.EqualFold(planName,"pro") {planName="Ultra"}
	} else if planName=="" {
		planName="Pro";if strings.Contains(strings.ToLower(tierName),"free"){planName="Free"}
	}
	var credits any
	for _,v:=range jsonx.Arr(t["availableCredits"]) {
		cr:=jsonx.Obj(v)
		if n:=jsonx.Num(cr["creditAmount"]);n>0 && cr["creditType"]=="GOOGLE_ONE_AI" {credits=n;break}
	}
	return obj{"status":status,"name":name,"email":email,"tierId":tierID,"tierName":tierName,
		"tierMultiplier":mult,"planName":planName,"aiCredits":credits,"totalConversations":count}
}

func (b *Builder) contextModels(active obj) []obj {
	type group struct {id,label string;members []string;capacity int64;options map[string]bool}
	order:=[]string{}
	groups:=make(map[string]*group)
	capacities:=make(map[string]int64)
	available:=[]obj{b.live.availableModels}
	for _,key:=range []string{"commandModelConfigs","modelConfigs","configByModelID","configs"} {available=append(available,jsonx.Obj(b.live.contextModels[key]))}
	for _,items:=range available {
		for _,v:=range items {
			c:=jsonx.Obj(v);id:=jsonx.Str(c["model"])
			cap:=jsonx.Int(c["maxTokens"])-jsonx.Int(c["maxOutputTokens"])
			if id!="" && cap>0 && (capacities[id]==0 || cap<capacities[id]) {capacities[id]=cap}
		}
	}
	for _,v:=range b.configs() {
		c:=jsonx.Obj(v);id:=jsonx.Str(jsonx.Obj(c["modelOrAlias"])["model"])
		if !strings.HasPrefix(id,"MODEL_") || id=="MODEL_UNKNOWN" || id=="MODEL_UNSPECIFIED" || c["disabled"]==true {continue}
		up:=tidyModel(jsonx.Str(c["modelId"]))
		label:=jsonx.First(c["label"],id)
		for _,suffix:=range []string{"low","medium","high","xhigh","extra-high","max"} {
			if strings.HasSuffix(up,"-"+suffix) && strings.HasSuffix(strings.ToLower(label)," ("+suffix+")") {
				up=strings.TrimSuffix(up,"-"+suffix);label=label[:len(label)-len(suffix)-3];break
			}
		}
		key:=id;if up!="" && !strings.HasPrefix(up,"model_") {key="model:"+up}
		cap:=capacities[id]
		options:=make(map[string]bool)
		for _,x:=range jsonx.Arr(c["contextWindowOptions"]) {
			m:=jsonx.Obj(x);if k:=jsonx.Str(m["name"]);k!="" && !strings.EqualFold(k,"default") {options[k]=m["expensive"]==true}
		}
		g:=groups[key]
		if g==nil {
			g=&group{id:key,label:label,capacity:cap,options:options};groups[key]=g;order=append(order,key)
		} else {
			g.capacity=min(g.capacity,cap)
			for key,exp:=range g.options {if v,ok:=options[key];ok {g.options[key]=v||exp} else {delete(g.options,key)}}
		}
		if !slices.Contains(g.members,id){g.members=append(g.members,id)}
	}
	out:=make([]obj,0,len(groups))
	for _,key:=range order {
		g:=groups[key]
		opts:=[]obj{}
		for k,exp:=range g.options {opts=append(opts,obj{"name":k,"expensive":exp})}
		slices.SortFunc(opts,func(a,b obj)int{return cmp.Compare(jsonx.Str(a["name"]),jsonx.Str(b["name"]))})
		if len(opts)==0 && g.capacity>0 {
			seen:=make(map[int64]bool)
			for _,n:=range []int64{128000,256000,384000,512000,768000,900000,g.capacity} {
				if n<=g.capacity && !seen[n] {seen[n]=true;opts=append(opts,obj{"name":strconv.FormatInt(n,10),"tokens":n})}
			}
		}
		var reported any
		activeKey:="model:"+tidyModel(jsonx.Str(active["activeModelUpstream"]))
		if key==activeKey {reported=jsonx.Obj(active["context"])["compactionLimitTokens"]}
		out=append(out,obj{"id":key,"label":g.label,"members":g.members,"capacity":g.capacity,"options":opts,"reportedLimitTokens":reported})
	}
	return out
}

func (b *Builder) quotaPayload(q quotaState,m model,cfg settings.Values,usage obj,index map[string]ledger.Summary,now time.Time) obj {
	pools:=make([]*quotaPool,0,len(q.pools))
	for _,p:=range q.pools {pools=append(pools,p)}
	slices.SortFunc(pools,func(a,b *quotaPool)int{
		order:=[]string{"Gemini","Argon","Carbon","Claude & GPT"}
		i,j:=slices.Index(order,a.key),slices.Index(order,b.key)
		if i<0 {i=len(order)};if j<0 {j=len(order)}
		if i!=j {return cmp.Compare(i,j)};return cmp.Compare(a.key,b.key)
	})
	p:=q.active(m,"")
	values:=make([]obj,len(pools))
	var active obj
	for i,v:=range pools {values[i]=v.value();if v==p {active=values[i]}}
	fetchedAt:=int64(0)
	if !b.live.quotaAt.IsZero() {fetchedAt=b.live.quotaAt.UnixMilli()}
	if b.endpointID=="" && fetchedAt>0 && fetchedAt!=b.lastHistory && b.live.quotaError=="" {
		recordQuotaHistory(b.Paths.File(historyFile),b.live.account,pools,fetchedAt)
		b.lastHistory=fetchedAt
	}
	helper:=b.observeQuota(values,index,jsonx.Str(active["poolKey"]),cfg,usage!=nil,now)
	if b.endpointID=="" && cfg["experimentalQuotaReservation"]!=false && len(values)>0 {
		refreshReservation(b.Paths,b.live.account,pools,values,now.UnixMilli(),!helper && usage!=nil && fetchedAt>0 && b.live.quotaError=="")
	}
	week:=obj{"isOfficial":false,"poolFamily":"","title":"本周用量","calls":0,"tokens":0,
		"costUsd":0,"unpricedCalls":0,"usedPct":nil,"remainingPct":nil,"remainingIntPct":nil,"resetTime":nil}
	if p!=nil && p.weekly!=nil && cfg["weeklyLimitMode"]=="official" {
		week["isOfficial"],week["poolFamily"],week["title"]=true,p.key,p.label
		week["calls"],week["tokens"],week["costUsd"],week["unpricedCalls"]=p.useWeekly.calls,p.useWeekly.tokens(),p.useWeekly.cost,p.useWeekly.unpriced
		week["usedPct"],week["remainingPct"],week["remainingIntPct"],week["resetTime"]=active["weeklyUsedPct"],active["weeklyRemainingPct"],active["weeklyRemainingIntPct"],active["weeklyResetTime"]
	} else {
		weekUsage:=jsonx.Obj(jsonx.Obj(jsonx.Obj(usage["presets"])["week"])["account"])
		if weekUsage==nil && b.poolUseAccount==strings.ToLower(b.live.account) {weekUsage=b.poolWeek}
		for _,key:=range []string{"calls","costUsd","unpricedCalls"} {if weekUsage[key]!=nil {week[key]=weekUsage[key]}}
		week["tokens"]=jsonx.Int(weekUsage["totalTokens"])
		value,limit:=jsonx.Num(week["tokens"]),jsonx.Num(cfg["weeklyTokenBudget"])
		if cfg["weeklyLimitMode"]=="custom_cost" {value,limit=jsonx.Num(week["costUsd"]),jsonx.Num(cfg["weeklyCostBudget"])}
		if cfg["weeklyLimitMode"]!="official" && limit>0 {
			pct:=min(100,max(0,value/limit*100))
			week["usedPct"],week["remainingPct"],week["remainingIntPct"]=round(pct,1),round(100-pct,1),int(100-pct)
		}
	}
	ready:=0
	var eqUSD,eqTokens float64
	capacityPools:=[]obj{}
	for _,p:=range values {
		if p["hasWeekly"]!=true {continue}
		rt:=jsonx.Obj(p["rateEstimate"])
		u,t:=jsonx.Num(rt["eqFullWeeklyUsd"]),jsonx.Num(rt["eqFullWeeklyTokens"])
		if u>0 {ready++;eqUSD+=u;eqTokens+=t}
		capacityPools=append(capacityPools,obj{"poolKey":p["poolKey"],"poolLabel":p["poolLabel"],"eqFullWeeklyUsd":rt["eqFullWeeklyUsd"],
			"eqFullWeeklyTokens":rt["eqFullWeeklyTokens"],"isPreliminary":rt["isPreliminaryWeekly"]})
	}
	capacityStatus:="unavailable";if ready>0 {capacityStatus="ready";if ready<len(capacityPools){capacityStatus="partial"}}
	var quotaErr any
	if b.live.quotaError!="" {quotaErr=b.live.quotaError}
	return obj{"meta":obj{"fetchedAtMs":fetchedAt,"hasOfficialData":b.live.quota!=nil,"isStale":b.live.quota!=nil && (quotaErr!=nil || b.accountError!=""),
		"refreshFailed":quotaErr!=nil,"error":quotaErr,"errorMessage":quotaErr},
		"activePool":active,"pools":values,"weekly":week,"weeklyCapacityEstimate":obj{"status":capacityStatus,"totalEqWeeklyUsd":eqUSD,
			"totalEqWeeklyTokens":eqTokens,"readyPoolCount":ready,"totalPoolCount":len(capacityPools),"hasPreliminary":ready<len(capacityPools),"pools":capacityPools}}
}

func (b *Builder) persistCLI(c obj,running []obj,quotas obj,now time.Time) {
	a:=jsonx.Obj(c["aggregated"])
	ac:=obj{"cascadeId":c["cascadeId"],"usedPct":jsonx.Obj(a["context"])["compactionUsedPct"]}
	for _,k:=range []string{"isRunning","stepCount","latestTokPerSec","avgTokPerSec","latestTtftSec","lastKnownTtftSec","latestStepCostUsd","sessionCostUsd","latestCacheHitPct","latestPromptTokens","totalTokens","latestAnomaly"} {ac[k]=a[k]}
	waiting:=[]string{}
	subs:=int64(0)
	for _,v:=range running {
		subs+=jsonx.Int(v["runningSubagentCount"])
		if v["status"]=="waiting" || jsonx.Obj(v["mainActivity"])["phase"]=="waiting" {
			waiting=append(waiting,strings.ToLower(jsonx.Str(v["cascadeId"])))
		}
	}
	slices.Sort(waiting)
	next:=obj{"runningCount":len(running),"runningSubCount":subs,"hasWaiting":len(waiting)>0,"waitingCascadeIds":waiting,"quotas":quotas,"activeConversation":ac}
	path:=b.Paths.File(settings.StatusSnapshot)
	var old obj
	_ = fsatomic.ReadJSON(path,&old)
	age:=now.UnixMilli()-jsonx.Int(old["updatedAtMs"])
	keepLive:=len(running)>0 && age>=12*time.Second.Milliseconds()
	keepQuota:=jsonx.Obj(quotas["meta"])["hasOfficialData"]==true && age>=3*time.Hour.Milliseconds()
	if !keepLive && !keepQuota && bytes.Equal(snapshotContent(next),snapshotContent(old)) {return}
	next["updatedAtMs"]=now.UnixMilli()
	_ = fsatomic.WriteJSON(path,next)
}

func snapshotContent(value obj) []byte {
	if value==nil {return nil}
	v:=maps.Clone(value); delete(v,"updatedAtMs")
	q:=maps.Clone(jsonx.Obj(v["quotas"]))
	if q!=nil {
		meta:=maps.Clone(jsonx.Obj(q["meta"]));delete(meta,"fetchedAtMs");q["meta"]=meta;v["quotas"]=q
	}
	b,_:=json.Marshal(v);return b
}
