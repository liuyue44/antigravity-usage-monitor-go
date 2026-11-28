package ledger

import (
	"strconv"
	"strings"
	"time"

	"usage-monitor/internal/jsonx"
)

func nativeDuration(v any) *float64 {
	switch x:=v.(type) {
	case string: return optional(strings.TrimSuffix(strings.TrimSpace(x),"s"))
	case jsonx.Object:
		n:=jsonx.Num(x["seconds"])+jsonx.Num(x["nanos"])/1e9
		return &n
	default: return optional(v)
	}
}

func NormalizeRPCStep(v,gen jsonx.Object,index int) (Step,bool) {
	m:=jsonx.Obj(v["metadata"])
	p:=jsonx.Obj(v["plannerResponse"])
	chat:=jsonx.Obj(gen["chatModel"])
	for _,g:=range jsonx.Arr(m["generatorMetadata"]) {
		if inline:=jsonx.Obj(jsonx.Obj(g)["chatModel"]);inline!=nil {chat=inline;break}
	}
	u:=jsonx.Obj(m["modelUsage"])
	if retries:=jsonx.Arr(m["retryInfos"]);u==nil && len(retries)>0 {u=jsonx.Obj(jsonx.Obj(retries[0])["usage"])}
	genUsage:=jsonx.Obj(chat["usage"])
	if n,ok:=jsonx.Number(jsonx.Obj(m["sourceTrajectoryStepInfo"])["stepIndex"]); ok {index=int(n)}
	s:=Step{Index:index,Created:jsonx.Millis(m["createdAt"]),Model:jsonx.First(u["model"],genUsage["model"],chat["model"],m["generatorModel"]),
		ResponseModel:jsonx.First(chat["responseModel"],u["responseModel"]),Provider:jsonx.First(u["apiProvider"],chat["apiProvider"]),
		Display:jsonx.Str(chat["modelDisplayName"]),IdentityVersion:1,
		Input:jsonx.Int(u["inputTokens"]),Cached:jsonx.Int(u["cacheReadTokens"]),Output:jsonx.Int(u["outputTokens"]),
		Thinking:jsonx.Int(u["thinkingOutputTokens"]),Response:jsonx.Int(u["responseOutputTokens"]),
		TTFT:nativeDuration(chat["timeToFirstToken"]),Detail:jsonx.Object{},
	}
	if s.Model!="" {s.ModelSource="usage.model"}
	if p["thinkingTokens"]!=nil {s.Thinking=jsonx.Int(p["thinkingTokens"])} else if u["thinkingOutputTokens"]==nil {s.Thinking=jsonx.Int(genUsage["thinkingOutputTokens"])}
	if p["responseTokens"]!=nil {s.Response=jsonx.Int(p["responseTokens"])} else if u["responseOutputTokens"]==nil {s.Response=jsonx.Int(genUsage["responseOutputTokens"])}
	typ,status:=jsonx.Str(v["type"]),jsonx.Str(v["status"])
	errorStep:=strings.HasSuffix(typ,"ERROR_MESSAGE") || jsonx.Obj(v["errorMessage"])!=nil
	if !errorStep && u==nil {return s,false}
	if strings.HasSuffix(typ,"CHECKPOINT") {s.Flags|=Compaction}
	if strings.HasSuffix(typ,"GENERATE_IMAGE") {s.Flags|=ImageGen}
	if strings.TrimSpace(jsonx.First(p["modifiedResponse"],p["response"]))!="" {s.Flags|=Visible}
	if len(jsonx.Arr(p["toolCalls"]))>0 || m["toolCall"]!=nil {s.Flags|=ToolCalls}
	if status=="" || strings.HasSuffix(status,"DONE") || strings.HasSuffix(status,"CLEARED") {s.Flags|=Complete}
	if m["finishedGeneratingAt"]==nil && strings.HasSuffix(status,"CLEARED") {s.Flags &^= Complete}
	for _, source := range []any{m["retryInfos"],chat["retryInfos"]} {
		for _,r:=range jsonx.Arr(source) {
			retry:=jsonx.Obj(r);d:=nativeDuration(retry["retryDelay"]); var delay float64; if d!=nil {delay=*d}
			if e,code:=jsonx.Str(retry["error"]),int(jsonx.Int(retry["reasonCode"])); e!="" || code!=0 {addAnomaly(&s,clip(e,320),code,delay,true)}
		}
	}
	if e:=jsonx.Obj(jsonx.Obj(v["errorMessage"])["error"]); len(e)>0 {
		addAnomaly(&s,clip(jsonx.First(e["userErrorMessage"],e["shortError"]),320),int(jsonx.Int(e["errorCode"])),0,false)
	}
	if errorStep {return s,false}
	limit:=jsonx.Obj(jsonx.Obj(chat["chatStartMetadata"])["contextWindowMetadata"])
	for _,key:=range []string{"estimatedTokensUsed","maxContextTokens"} {if limit[key]!=nil {s.Detail[key]=limit[key]}}
	if groups:=jsonx.Arr(jsonx.Obj(limit["tokenBreakdown"])["groups"]); len(groups)>0 {
		c:=jsonx.Object{}
		for _,g:=range groups {contextGroup(c,jsonGroup(jsonx.Obj(g),0))}
		c["totalTokens"]=jsonx.Obj(limit["tokenBreakdown"])["totalTokens"]
		s.Detail["contextBreakdown"]=c
	}
	s.Detail["nativeStreamSec"],s.Detail["thinkingDurationSec"]=nativeDuration(chat["streamingDuration"]),nativeDuration(p["thinkingDuration"])
	for _,k:=range []string{"createdAt","finishedGeneratingAt","completedAt"} {if m[k]!=nil {s.Detail[k]=m[k]}}
	start:=jsonx.Str(m["createdAt"])
	end:=jsonx.First(m["finishedGeneratingAt"],m["completedAt"])
	from,fromErr:=time.Parse(time.RFC3339Nano,start)
	to,toErr:=time.Parse(time.RFC3339Nano,end)
	if fromErr==nil && toErr==nil {setTiming(&s,to.Sub(from).Seconds())} else {Timing(&s,jsonx.Millis(end))}
	if s.TPS==nil {
		for _,reason:=range []string{"canceled","error","interrupted"} {if strings.HasSuffix(status,strings.ToUpper(reason)) {s.Reason=reason}}
	}
	return s,true
}

func jsonGroup(m jsonx.Object, depth int) tokenGroup {
	g:=tokenGroup{name:jsonx.Str(m["name"]),tokens:jsonx.Int(m["numTokens"])}
	for i,k:=range []string{"","SYSTEM_PROMPT","TOOLS","RULES","MCP_TOOLS","SKILLS","SUBAGENTS","CHAT_MESSAGES","WORKFLOWS","PLUGINS","FLOWS"} {
		if jsonx.Str(m["type"])=="TOKEN_TYPE_"+k {g.typ=uint64(i);break}
	}
	if depth<3 {for _,c:=range jsonx.Arr(m["children"]) {g.children=append(g.children,jsonGroup(jsonx.Obj(c),depth+1))}}
	return g
}

func FromRPC(id string,r jsonx.Object,rejected *[]StepSlot) (Summary,[]Step) {
	v:=jsonx.Obj(r["trajectory"]); if v==nil {v=r}
	m:=jsonx.Obj(v["metadata"])
	c:=Summary{ID:id,ParentID:jsonx.Str(m["parentConversationId"]),RootID:jsonx.Str(m["rootConversationId"]),Created:jsonx.Millis(m["createdAt"]),
		AgentName:jsonx.Str(jsonx.Obj(m["subagentSpec"])["role"])}
	if c.AgentName!="" {c.AgentKind="subagent"}
	gens:=make(map[int]jsonx.Object)
	for _,source:=range []any{r["generatorMetadata"],v["generatorMetadata"]} {
		for _,x:=range jsonx.Arr(source) {
			g:=jsonx.Obj(x)
			for _,idx:=range jsonx.Arr(g["stepIndices"]) {gens[int(jsonx.Int(idx))]=g}
		}
	}
	raw:=jsonx.Arr(v["steps"])
	c.Count=len(raw)
	start:=max(0,len(raw)-maxTrajectorySteps)
	out:=make([]Step,0,min(len(raw),128))
	turn,latestTurn:=0,0
	var prompt string
	var first,media bool
	var pendingAnomaly jsonx.Object
	for i,x:=range raw[start:] {
		idx:=start+i
		s:=jsonx.Obj(x)
		meta:=jsonx.Obj(s["metadata"])
		info:=jsonx.Obj(meta["sourceTrajectoryStepInfo"])
		if origin:=jsonx.Str(info["cascadeId"]); origin!="" && !strings.EqualFold(origin,id) {continue}
		if u:=jsonx.Obj(s["userInput"]); len(u)>0 {
			if len(out)>0 {last:=&out[len(out)-1];last.Anomaly=mergeAnomalies(last.Anomaly,pendingAnomaly)}
			pendingAnomaly=nil
			turn++; first=true
			c.TaskSteps,c.ActivityTool,c.ActivityStarted=nil,"",jsonx.Millis(meta["createdAt"])
			prompt=clip(jsonx.First(u["query"],u["userResponse"]),8000)
			media=len(jsonx.Arr(u["images"]))>0
			if c.Title=="" {c.Title=clip(prompt,240)}
		}
		if plan:=rpcTaskProgress(s);plan!=nil {c.TaskSteps=plan}
		if tool:=jsonx.Str(jsonx.Obj(meta["toolCall"])["name"]);tool!="" {c.ActivityTool=clip(tool,120)}
		g:=gens[idx]
		if info["stepIndex"]!=nil && gens[int(jsonx.Int(info["stepIndex"]))]!=nil {g=gens[int(jsonx.Int(info["stepIndex"]))]}
		step,ok:=NormalizeRPCStep(s,g,idx)
		c.Modified=max(c.Modified,jsonx.Millis(meta["createdAt"]),jsonx.Millis(meta["completedAt"]))
		if !ok {
			pendingAnomaly=mergeAnomalies(pendingAnomaly,step.Anomaly)
			if rejected!=nil && !strings.HasSuffix(jsonx.Str(s["type"]),"GENERATE_IMAGE") {
				*rejected=append(*rejected,StepSlot{step.Index,step.Created})
			}
			continue
		}
		step.Anomaly=mergeAnomalies(pendingAnomaly,step.Anomaly)
		pendingAnomaly=nil
		step.Detail["turnIndex"],step.Detail["isTurnStart"]=turn,first
		if first {
			step.Detail["turnPrompt"],step.Detail["turnPromptClean"]=prompt,prompt
			step.Detail["turnHasMedia"],step.Detail["turnMediaOnly"]=media,media&&prompt==""
		}
		first=false; latestTurn=turn
		out=append(out,step)
	}
	if len(out)>0 {last:=&out[len(out)-1];last.Anomaly=mergeAnomalies(last.Anomaly,pendingAnomaly)}
	for i:=range out {out[i].Detail["isLatestTurn"]=jsonx.Int(out[i].Detail["turnIndex"])==int64(latestTurn)}
	c.Signature=StepSourceVersion+"rpc:"+strconv.FormatInt(c.Modified,10)+":"+strconv.Itoa(c.Count)
	return c,out
}
