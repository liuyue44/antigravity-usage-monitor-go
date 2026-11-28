package ledger

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"strings"

	"usage-monitor/internal/jsonx"
)

type wireField struct {
	num int
	kind byte
	v uint64
	b []byte
}

var errWire = errors.New("invalid protobuf wire field")

// wire visits a message without copying length-delimited values. A malformed
// record stops at its boundary, leaving other rows readable.
func wire(b []byte, visit func(wireField)) error {
	for len(b) != 0 {
		tag,n := binary.Uvarint(b)
		if n <= 0 || tag>>3 == 0 || tag>>3 > (1<<29)-1 { return errWire }
		b = b[n:]
		f := wireField{num:int(tag>>3),kind:byte(tag&7)}
		switch f.kind {
		case 0:
			value, n := binary.Uvarint(b)
			if n <= 0 { return errWire }
			f.v,b = value,b[n:]
		case 1:
			if len(b)<8 { return errWire }; f.v,b = binary.LittleEndian.Uint64(b),b[8:]
		case 2:
			n,m := binary.Uvarint(b)
			if m <= 0 || n > uint64(len(b)-m) { return errWire }
			b = b[m:]; f.b,b = b[:int(n)],b[int(n):]
		case 5:
			if len(b)<4 { return errWire }; f.v,b = uint64(binary.LittleEndian.Uint32(b)),b[4:]
		default: return errWire
		}
		visit(f)
	}
	return nil
}

func timeParts(b []byte) (sec, nanos int64) {
	_ = wire(b,func(f wireField) {
		if f.kind != 0 { return }
		switch f.num { case 1: sec = int64(f.v); case 2: nanos = int64(int32(f.v)) }
	})
	return
}

func timestamp(b []byte) int64 {
	sec,nanos := timeParts(b)
	return sec*1000+nanos/1e6
}

func timestampNS(b []byte) int64 {
	sec, nanos := timeParts(b)
	return sec*1e9 + nanos
}

func duration(b []byte) *float64 {
	sec,nanos := timeParts(b)
	n := float64(sec)+float64(nanos)/1e9
	if n < 0 { return nil }
	return &n
}

var staticModels = map[uint64]string{
	235:"MODEL_CHAT_20706",246:"MODEL_GOOGLE_GEMINI_2_5_PRO",269:"MODEL_CHAT_23310",
	281:"MODEL_CLAUDE_4_SONNET",282:"MODEL_CLAUDE_4_SONNET_THINKING",290:"MODEL_CLAUDE_4_OPUS",291:"MODEL_CLAUDE_4_OPUS_THINKING",
	312:"MODEL_GOOGLE_GEMINI_2_5_FLASH",313:"MODEL_GOOGLE_GEMINI_2_5_FLASH_THINKING",327:"MODEL_GOOGLE_GEMINI_FOR_GOOGLE_2_5_PRO",
	329:"MODEL_GOOGLE_GEMINI_2_5_FLASH_THINKING_TOOLS",330:"MODEL_GOOGLE_GEMINI_2_5_FLASH_LITE",332:"MODEL_GOOGLE_GEMINI_2_5_FLASH_IMAGE_PREVIEW",
	333:"MODEL_CLAUDE_4_5_SONNET",334:"MODEL_CLAUDE_4_5_SONNET_THINKING",340:"MODEL_CLAUDE_4_5_HAIKU",
	341:"MODEL_CLAUDE_4_5_HAIKU_THINKING",342:"MODEL_OPENAI_GPT_OSS_120B_MEDIUM",
}

var providers = map[uint64]string{
	1:"API_PROVIDER_INTERNAL",3:"API_PROVIDER_GOOGLE_VERTEX",24:"API_PROVIDER_GOOGLE_GEMINI",
	26:"API_PROVIDER_ANTHROPIC_VERTEX",30:"API_PROVIDER_GOOGLE_EVERGREEN",31:"API_PROVIDER_OPENAI_VERTEX",32:"API_PROVIDER_OPENAI_RESPONSES_VERTEX",
}

func modelEnum(n uint64) string {
	if n >= 1000 && n < 100000 { return fmt.Sprintf("MODEL_PLACEHOLDER_M%d",n-1000) }
	return staticModels[n]
}

func decodeUsage(b []byte, s *Step) {
	_ = wire(b,func(f wireField) {
		if f.kind == 2 && f.num == 1 { s.Model = string(f.b); s.ModelSource="usage.model"; return }; if f.kind != 0 { return }
		switch f.num {
		case 1: s.Model = modelEnum(f.v); s.ModelSource="usage.model"
		case 2: s.Input = int64(f.v)
		case 3: s.Output = int64(f.v)
		case 5: s.Cached = int64(f.v)
		case 6: s.Provider = providers[f.v]
		case 9: s.Thinking = int64(f.v)
		case 10: s.Response = int64(f.v)
		}
	})
}

type tokenGroup struct {
	name string
	typ uint64
	tokens int64
	children []tokenGroup
}

func readGroup(b []byte, depth int) (g tokenGroup) {
	_ = wire(b,func(f wireField) {
		switch {
		case f.num == 1 && f.kind == 2: g.name = string(f.b)
		case f.num == 2 && f.kind == 0: g.typ = f.v
		case f.kind == 0 && (f.num == 4 || depth > 0 && f.num == 3): g.tokens = int64(int32(f.v))
		case f.kind == 2 && depth < 3 && (f.num == 5 || depth > 0 && f.num == 2): g.children = append(g.children,readGroup(f.b,depth+1))
		}
	})
	return
}

func contextGroup(c jsonx.Object, g tokenGroup) {
	key := ""
	name := strings.ToLower(g.name)
	switch g.typ {
	case 1: key = "systemPromptTokens"
	case 2: key = "systemToolsTokens"
	case 3: key = "userRulesTokens"
	case 4: key = "mcpToolsTokens"
	case 5,8,9,10: key = "skillsTokens"
	case 6: key = "subagentTokens"
	case 7:
		c["messagesTokens"] = jsonx.Int(c["messagesTokens"])+g.tokens
		for _, child := range g.children { contextGroup(c,child) }
		return
	}
	if key == "" {
		switch {
		case strings.Contains(name,"checkpoint") || strings.Contains(name,"summary"): key = "checkpointTokens"
		case strings.Contains(name,"subagent"): key = "subagentTokens"
		case strings.Contains(name,"assistant") || strings.Contains(name,"model"): key = "assistantTokens"
		case strings.Contains(name,"tool"): key = "toolResultsTokens"
		case strings.Contains(name,"user") || strings.Contains(name,"human"): key = "userInputTokens"
		}
	}
	if key != "" { c[key] = jsonx.Int(c[key])+g.tokens } else {
		for _, child := range g.children { contextGroup(c,child) }
	}
}

func contextProto(b []byte, full bool) jsonx.Object {
	out := jsonx.Object{}
	_ = wire(b,func(f wireField) {
		switch {
		case f.num == 1 && f.kind == 0: out["estimatedTokensUsed"] = int64(int32(f.v))
		case f.num == 4 && f.kind == 0: out["maxContextTokens"] = int64(int32(f.v))
		case f.num == 3 && f.kind == 2 && full:
			c := jsonx.Object{}
			_ = wire(f.b,func(g wireField){
				if g.num == 1 && g.kind == 2 { contextGroup(c, readGroup(g.b,0)) }
				if g.num == 2 && g.kind == 0 { c["totalTokens"] = int64(int32(g.v)) }
			})
			if len(c)>0 { out["contextBreakdown"] = c }
		}
	})
	return out
}

type genMeta struct {
	Step
	indices []int
	parent,root,origin string
}

func decodeGenerator(b []byte, full bool) (g genMeta, err error) {
	g.Detail = jsonx.Object{}
	var errChat error
	err = wire(b,func(f wireField) {
		if f.num == 2 && f.kind == 0 { g.indices = append(g.indices,int(f.v)); return }
		if f.num == 2 && f.kind == 2 {
			for packed := f.b; len(packed)>0; {
				v,n := binary.Uvarint(packed); if n<=0 { errChat = errWire; break }
				g.indices = append(g.indices,int(v)); packed = packed[n:]
			}
			return
		}
		if f.num != 1 || f.kind != 2 { return }
		errChat = wire(f.b,func(c wireField){
			switch {
			case c.num == 3 && c.kind == 0 && g.Model == "": g.Model = modelEnum(c.v)
			case c.num == 4 && c.kind == 2: decodeUsage(c.b,&g.Step)
			case c.num == 9 && c.kind == 2:
				_ = wire(c.b,func(x wireField){
					if x.num == 10 && x.kind == 2 {
						for k,v:=range contextProto(x.b,full) {g.Detail[k]=v}
					}
				})
			case c.num == 11 && c.kind == 2: g.TTFT = duration(c.b)
			case c.num == 12 && c.kind == 2: g.Detail["nativeStreamSec"] = duration(c.b)
			case c.num == 14 && c.kind == 0: g.Detail["retryCount"] = int(c.v)
			case c.num == 17 && c.kind == 2: addRetry(&g.Step,c.b)
			case c.num == 19 && c.kind == 2: g.ResponseModel = string(c.b)
			case c.num == 21 && c.kind == 2: g.Display = string(c.b)
			case c.num == 20 && c.kind == 2:
				var k,v string
				_ = wire(c.b,func(x wireField){ if x.kind == 2 { if x.num == 1 { k=string(x.b) }; if x.num == 2 { v=string(x.b) } } })
				switch k {
				case "cascade_id": g.origin=v
				case "root_cascade_id": g.root=v
				case "parent_cascade_id": g.parent=v
				case "model_enum": if v != "MODEL_UNKNOWN" && v != "MODEL_UNSPECIFIED" && v != "0" { g.Model = v }
				case "used_claude": if v == "true" && g.Provider == "" { g.Provider = "API_PROVIDER_ANTHROPIC" }
				}
			}
		})
	})
	if err == nil { err = errChat }
	return
}

func addRetry(s *Step,b []byte) []byte {
	var message string
	var code int
	var delay float64
	var usage []byte
	_ = wire(b,func(f wireField){
		switch {
		case f.num==2 && f.kind==2: usage=f.b
		case f.num==3 && f.kind==2: message=clip(string(f.b),320)
		case f.num==5 && f.kind==0: code=int(f.v)
		case f.num==7 && f.kind==2: if d:=duration(f.b); d!=nil {delay=*d}
		}
	})
	if message!="" || code>0 { addAnomaly(s,message,code,delay,true) }
	return usage
}

func addAnomaly(s *Step,msg string, code int, delay float64, retry bool) {
	kind,severity:="error","warning"
	x:=strings.ToLower(msg)
	switch {
	case code==429 || strings.Contains(x,"rate limit") || strings.Contains(x,"resource_exhausted"): kind,severity="rate_limit","danger"
	case code==401 || code==403 || code==404 || strings.Contains(x,"authentication") || strings.Contains(x,"permission denied") || strings.Contains(x,"model not found"): kind,severity="auth_or_model","danger"
	case code==408 || code==504 || strings.Contains(x,"timeout") || strings.Contains(x,"deadline"): kind="timeout"
	case code>=500 || strings.Contains(x,"unavailable") || strings.Contains(x,"overload"): kind="server_error"
	}
	if s.Anomaly==nil { s.Anomaly=jsonx.Object{"events":[]jsonx.Object{},"byKind":jsonx.Object{}} }
	a:=s.Anomaly
	by:=jsonx.Obj(a["byKind"]); by[kind]=jsonx.Int(by[kind])+1
	a["count"]=jsonx.Int(a["count"])+1
	a["totalDelaySec"]=jsonx.Num(a["totalDelaySec"])+delay
	if a["primaryKind"]==nil || severity=="danger" { a["primaryKind"],a["severity"]=kind,severity }
	if severity=="danger" { a["dangerCount"]=jsonx.Int(a["dangerCount"])+1 }
	events,_:=a["events"].([]jsonx.Object)
	if len(events)<8 { a["events"]=append(events,jsonx.Object{"kind":kind,"severity":severity,"message":msg,"code":code,"delaySec":delay,"isRetry":retry}) }
}

type stepMeta struct {
	origin string
	created, finished, completed int64
	hasUsage bool
}

func decodeStepMeta(b []byte,s *Step) (stepMeta,error) {
	var m stepMeta
	var firstRetry []byte
	var sawRetry bool
	err:=wire(b,func(f wireField){
		if f.kind==0 && f.num==11 && s.Model=="" { s.Model=modelEnum(f.v); return }
		if f.kind!=2 { return }
		switch f.num {
		case 1: m.created=timestampNS(f.b)
		case 4:
			s.Flags|=ToolCalls
			name,args:=decodeToolCall(f.b)
			if name!="" {s.Detail["toolName"]=clip(name,120)}
			if steps:=toolActivity(name,args);steps!=nil {s.Detail["taskSteps"]=steps}
		case 6: s.Detail["viewableAtMs"]=timestamp(f.b)
		case 7: m.finished=timestampNS(f.b)
		case 8: m.completed=timestampNS(f.b)
		case 9:
			decodeUsage(f.b,s)
			m.hasUsage=true
		case 20:
			_ = wire(f.b,func(x wireField){
				if x.num==2 && x.kind==0 {s.Index=int(x.v)}
				if x.num==4 && x.kind==2 {m.origin=string(x.b)}
			})
		case 28:
			u:=addRetry(s,f.b)
			if !sawRetry {firstRetry,sawRetry=u,true}
		case 32: s.Detail["startedAtMs"]=timestamp(f.b)
		}
	})
	if !m.hasUsage && firstRetry!=nil {decodeUsage(firstRetry,s);m.hasUsage=true}
	s.Created=m.created/1e6
	return m,err
}

func mergeAnomalies(a, b jsonx.Object) jsonx.Object {
	if a==nil {return b}
	if b==nil {return a}
	by:=maps.Clone(jsonx.Obj(a["byKind"]))
	a["byKind"]=by
	for k,v:=range jsonx.Obj(b["byKind"]) {by[k]=jsonx.Int(by[k])+jsonx.Int(v)}
	for _,k:=range []string{"count","dangerCount"} {a[k]=jsonx.Int(a[k])+jsonx.Int(b[k])}
	a["totalDelaySec"]=jsonx.Num(a["totalDelaySec"])+jsonx.Num(b["totalDelaySec"])
	if b["severity"]=="danger" && a["severity"]!="danger" {a["primaryKind"],a["severity"]=b["primaryKind"],b["severity"]}
	x,_:=a["events"].([]jsonx.Object)
	y,_:=b["events"].([]jsonx.Object)
	a["events"]=append(append([]jsonx.Object(nil),x...),y[:min(len(y),max(0,6-len(x)))]...)
	return a
}

func decodeStepPayload(b []byte,s *Step,full bool) (prompt string, subagents []string) {
	_ = wire(b,func(f wireField){
		if f.kind!=2 { return }
		switch f.num {
		case 19:
			_ = wire(f.b,func(x wireField) {
				if full && x.kind==2 && (x.num==1 || x.num==2) && prompt=="" {prompt=clip(string(x.b),8000)}
				if x.kind==2 && (x.num==4 || x.num==5) {s.Detail["turnHasMedia"]=true}
			})
		case 20:
			_ = wire(f.b,func(x wireField){
				switch {
				case x.kind==2 && (x.num==1 || x.num==8) && len(bytes.TrimSpace(x.b))>0: s.Flags|=Visible
				case x.kind==2 && x.num==7:
					s.Flags|=ToolCalls
					if full {
						name,args:=decodeToolCall(x.b)
						if steps:=toolActivity(name,args);steps!=nil {s.Detail["taskSteps"]=steps}
					}
				case x.kind==2 && x.num==11: s.Detail["thinkingDurationSec"]=duration(x.b)
				}
			})
		case 24:
			_ = wire(f.b,func(x wireField){
				if x.num!=3 || x.kind!=2 {return}
				var msg string; var code int
				_ = wire(x.b,func(y wireField){
					if (y.num==1 || y.num==2) && y.kind==2 && msg=="" {msg=clip(string(y.b),320)}
					if y.num==7 && y.kind==0 {code=int(y.v)}
				})
				if msg!="" || code!=0 {addAnomaly(s,msg,code,0,false)}
			})
		case 143:
			_ = wire(f.b,func(x wireField){
				if x.num!=2 || x.kind!=2 {return}
				_ = wire(x.b,func(y wireField){ if y.num==1 && y.kind==2 {subagents=append(subagents,string(y.b))} })
			})
		}
	})
	return
}

func trajectoryProto(b []byte,c *Summary) {
	_ = wire(b,func(f wireField){
		if f.kind!=2 {return}
		switch f.num {
		case 2: c.Created=timestamp(f.b)
		case 5: c.ParentID=string(f.b)
		case 6: c.RootID=string(f.b)
		case 8:
			c.AgentKind="subagent"
			_ = wire(f.b,func(x wireField){ if x.num==2 && x.kind==2 {c.AgentName=string(x.b)} })
		}
	})
}

func summaryProto(b []byte,c *Summary, side func(string)) {
	_ = wire(b,func(f wireField){
		switch {
		case f.num==1 && f.kind==2 && c.Title=="": c.Title=clip(string(f.b),240)
		case f.num==2 && f.kind==0 && c.Count==0: c.Count=int(f.v)
		case f.num==3 && f.kind==2 && c.Modified==0: c.Modified=timestamp(f.b)
		case f.num==5 && f.kind==0 && c.Status=="" && f.v>=1 && f.v<=4:
			c.Status=[]string{"","CASCADE_RUN_STATUS_IDLE","CASCADE_RUN_STATUS_RUNNING","CASCADE_RUN_STATUS_CANCELING","CASCADE_RUN_STATUS_BUSY"}[f.v]
		case f.num==7 && f.kind==2: c.Created=timestamp(f.b)
		case f.num==17 && f.kind==2: trajectoryProto(f.b,c)
		case f.num==20 && f.kind==0:
			switch f.v {case 17:c.Source="cli";case 22,23:c.Source="ide"}
		case f.num==21 && f.kind==0: c.NotIdle=c.NotIdle||f.v!=0
		case f.num==23 && f.kind==0: c.Killed=c.Killed||f.v!=0
		case f.num==24 && f.kind==2: c.ForkID=string(f.b)
		case f.num==15 && f.kind==2:
			_ = wire(f.b,func(a wireField){
				if a.num==1 && a.kind==2 && len(a.b)>0 {c.Title=clip(string(a.b),240)}
				if a.num==4 && a.kind==0 && a.v!=0 {c.Archived=true}
				if a.num==17 && a.kind==2 && len(a.b)>0 {side(string(a.b))}
			})
		}
	})
}

func clip(s string,n int) string {
	if len(s)<=n {return s}
	for n>0 && s[n]&0xC0==0x80 {n--}
	return s[:n]
}

// Timing uses the same total request window for per-step and aggregate speed.
func Timing(s *Step,end int64) {
	setTiming(s, float64(end-s.Created)/1000)
}

func setTiming(s *Step,seconds float64) {
	s.Measurement=MeasurementVersion
	if s.Response==0 {
		s.Thinking=min(s.Output,s.Thinking)
		s.Response=max(0,s.Output-s.Thinking)
	}
	if s.Has(Complete) && s.Created>0 && seconds>0 {
		s.Duration=&seconds
		switch {
		case s.Output<0: s.Reason="invalid_output_tokens"
		case seconds<.5: s.Reason="short_timing"
		case s.TTFT!=nil && *s.TTFT>seconds+.01: s.Reason="inconsistent_timing"
		default:
			v:=float64(s.Output)/seconds; s.TPS=&v
			if s.Output>=50 && !s.Has(Compaction|ImageGen) {s.Flags|=SpeedEligible}
		}
	}
	if s.Duration==nil {s.Flags &^= Complete}
	if !s.Has(SpeedEligible) && s.Reason=="" {
		switch {
		case s.Duration==nil: s.Reason="incomplete_or_invalid_timing"
		case s.Has(Compaction): s.Reason="compaction"
		case s.Output<50: s.Reason="short_sample"
		}
	}
}
