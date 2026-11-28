package ledger

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"usage-monitor/internal/jsonx"
)

const maxTrajectorySteps = 8192

type Local struct {
	Roots []string
	mu sync.Mutex
	at time.Time
	summaries map[string]Summary
	scans map[string]summaryScan
}

type summaryScan struct {
	signature string
	rows map[string]Summary
}

func SafeID(s string) bool {
	return s!="" && len(s)<=128 && !strings.ContainsAny(s,"/\\:\x00") && !strings.Contains(s,"..") && s!="."
}

func Source(root string) string {
	switch strings.ToLower(filepath.Base(root)) {
	case "antigravity-cli": return "cli"
	case "antigravity-ide","antigravity-idea": return "ide"
	default: return "desktop"
	}
}

func (l *Local) Invalidate() { l.mu.Lock(); l.at=time.Time{}; l.mu.Unlock() }

// Index keeps metadata only, including a signature of each SQLite and WAL
// pair. It never opens per-conversation databases.
func (l *Local) Index(ctx context.Context) map[string]Summary {
	l.mu.Lock(); defer l.mu.Unlock()
	if time.Since(l.at)<8*time.Second {return maps.Clone(l.summaries)}
	all:=make(map[string]Summary)
	if l.scans==nil {l.scans=make(map[string]summaryScan,len(l.Roots))}
	for _, root:=range l.Roots {
		for _, c := range l.scanSummaries(ctx,root) {
			id:=strings.ToLower(c.ID)
			previous,found:=all[id]
			if !found || c.Modified>=previous.Modified {all[id]=c}
		}
	}
	for _,root:=range l.Roots {
		if ctx.Err()!=nil {break}
		dir:=filepath.Join(root,"conversations")
		entries,_:=os.ReadDir(dir)
		for _,e:=range entries {
			ext:=strings.ToLower(filepath.Ext(e.Name()))
			if e.IsDir() || (ext!=".db" && ext!=".pb") {continue}
			id:=strings.TrimSuffix(e.Name(),filepath.Ext(e.Name()))
			if !SafeID(id) {continue}
			key:=strings.ToLower(id); c:=all[key]
			file:=filepath.Join(dir,e.Name())
			st,err:=e.Info(); if err!=nil {continue}
			if ext==".pb" {
				if !conversationUUID.MatchString(id) {continue}
				c.ID=id
				if c.Source=="" {c.Source=Source(root)}
				if c.Modified==0 {c.Modified=st.ModTime().UnixMilli()}
				if c.Title=="" {c.Title=annotationTitle(root,id)}
				all[key]=c
				continue
			}
			wal,_:=os.Stat(file+"-wal")
			m:=st.ModTime().UnixMilli()
			if wal!=nil && wal.Size()>32 {m=max(m,wal.ModTime().UnixMilli())}
			if c.File!="" && m<=c.FileModified {continue}
			c.ID,c.File,c.FileModified=id,file,m
			if c.Source=="" {c.Source=Source(root)}
			if c.Modified==0 {c.Modified=m}
			c.Signature=signature(file,st,wal)
			all[key]=c
		}
	}
	for _,root:=range l.Roots {
		if ctx.Err()!=nil {break}
		dir:=filepath.Join(root,"brain")
		entries,_:=os.ReadDir(dir)
		for _,e:=range entries {
			if !e.IsDir() || !SafeID(e.Name()) {continue}
			key:=strings.ToLower(e.Name())
			c:=all[key]
			if c.Transcript!="" {continue}
			file,st:=FindTranscript(root,e.Name())
			if st==nil {continue}
			c.ID,c.Transcript=e.Name(),file
			if c.Source=="" {c.Source=Source(root)}
			if c.Modified==0 {c.Modified=st.ModTime().UnixMilli()}
			if c.File=="" {c.Signature=signature(file,st,nil)}
			all[key]=c
		}
	}
	if ctx.Err()==nil {l.summaries,l.at=all,time.Now()}
	return maps.Clone(all)
}

func signature(path string,st,wal os.FileInfo) string {
	s:=StepSourceVersion+path+":"+strconv.FormatInt(st.ModTime().UnixNano(),10)+":"+strconv.FormatInt(st.Size(),10)
	if wal!=nil && wal.Size()>32 {s+=":"+strconv.FormatInt(wal.ModTime().UnixNano(),10)+":"+strconv.FormatInt(wal.Size(),10)}
	return s
}

var conversationUUID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var titleField = regexp.MustCompile(`(?m)^\s*title\s*:\s*("(?:\\.|[^"\\])*")`)

func annotationTitle(root,id string) string {
	f,err:=os.Open(filepath.Join(root,"annotations",id+".pbtxt"))
	if err!=nil {return ""}
	defer f.Close()
	b,err:=io.ReadAll(io.LimitReader(f,64<<10))
	if err!=nil {return ""}
	m:=titleField.FindSubmatch(b)
	if len(m)==0 {return ""}
	title,err:=strconv.Unquote(string(m[1]))
	if err!=nil {return ""}
	return clip(strings.TrimSpace(title),240)
}

func FindTranscript(root,cid string) (string,os.FileInfo) {
	if !SafeID(cid) {return "",nil}
	dir:=filepath.Join(root,"brain",cid,".system_generated","logs")
	for _,name:=range []string{"transcript.jsonl","transcript_full.jsonl"} {
		p:=filepath.Join(dir,name)
		if st,err:=os.Stat(p); err==nil && st.Mode().IsRegular() {return p,st}
	}
	return "",nil
}

func sourceEnum(raw, fallback string) string {
	switch strings.ToUpper(raw) {
	case "17","CLI","CORTEX_TRAJECTORY_SOURCE_CLI": return "cli"
	case "22","23","IDE","CORTEX_TRAJECTORY_SOURCE_VSCODE","CORTEX_TRAJECTORY_SOURCE_VISUAL_STUDIO": return "ide"
	}
	return fallback
}

func runStatus(raw string) string {
	if n,err:=strconv.Atoi(raw); err==nil && n>=1 && n<=4 {
		return []string{"","CASCADE_RUN_STATUS_IDLE","CASCADE_RUN_STATUS_RUNNING","CASCADE_RUN_STATUS_CANCELING","CASCADE_RUN_STATUS_BUSY"}[n]
	}
	return raw
}

func (l *Local) scanSummaries(ctx context.Context,root string) map[string]Summary {
	file:=filepath.Join(root,"conversation_summaries.db")
	st,err:=os.Stat(file)
	if errors.Is(err,os.ErrNotExist) {delete(l.scans,root);return nil}
	previous:=l.scans[root]
	if err!=nil {return previous.rows}
	wal,_:=os.Stat(file+"-wal")
	sig:=signature(file,st,wal)
	if sig==previous.signature {return previous.rows}
	rows,err:=readSummaries(ctx,root,file)
	if err!=nil {return previous.rows}
	l.scans[root]=summaryScan{sig,rows}
	return rows
}

func readSummaries(ctx context.Context,root,file string) (map[string]Summary,error) {
	out:=make(map[string]Summary)
	db,err:=openReadOnly(file); if err!=nil {return nil,err}; defer db.Close()
	keys:=[]string{"conversation_id","title","preview","status","source","parent_conversation_id","agent_name","not_fully_idle","killed","step_count","last_modified_time","workspace_uris","raw_summary"}
	available:=make(map[string]bool)
	info,err:=db.QueryContext(ctx,"PRAGMA table_info(conversation_summaries)")
	if err!=nil {return nil,err}
	for info.Next() {
		var cid,notnull,pk int; var name,typ string; var def any
		if info.Scan(&cid,&name,&typ,&notnull,&def,&pk)==nil {available[name]=true}
	}
	err=info.Err();info.Close()
	if err!=nil || !available[keys[0]] {return out,err}
	for i,k:=range keys {
		if !available[k] {keys[i]="NULL"} else if k!="raw_summary" {keys[i]="CAST("+k+" AS TEXT)"}
	}
	rows,err:=db.QueryContext(ctx,"SELECT "+strings.Join(keys,",")+" FROM conversation_summaries")
	if err!=nil {return nil,err}
	sides:=make(map[string]string)
	for rows.Next() {
		var vals [12][]byte; var raw []byte
		if rows.Scan(&vals[0],&vals[1],&vals[2],&vals[3],&vals[4],&vals[5],&vals[6],&vals[7],&vals[8],&vals[9],&vals[10],&vals[11],&raw)!=nil {continue}
		if !SafeID(string(vals[0])) {continue}
		id:=strings.ToLower(string(vals[0]))
		var workspace []string
		_ = json.Unmarshal(vals[11],&workspace)
		title:=vals[1]; if len(title)==0 {title=vals[2]}
		count,_:=strconv.Atoi(string(vals[9]))
		c:=Summary{ID:string(vals[0]),Title:clip(string(title),240),Status:runStatus(string(vals[3])),Source:sourceEnum(string(vals[4]),Source(root)),
			ParentID:string(vals[5]),AgentName:string(vals[6]),NotIdle:string(vals[7])=="1"||string(vals[7])=="true",
			Killed:string(vals[8])=="1"||string(vals[8])=="true",Count:count,Modified:jsonx.Millis(string(vals[10]))}
		if len(workspace)>0 {c.Workspace=workspace[0]}
		summaryProto(raw,&c,func(child string){sides[strings.ToLower(child)]=id})
		out[id]=c
	}
	err=rows.Err();rows.Close()
	if err!=nil {return nil,err}
	rows,err=db.QueryContext(ctx,"SELECT conversation_id,parent_id FROM conversation_parents")
	if err==nil {
		for rows.Next() {
			var id,p string
			if rows.Scan(&id,&p)==nil {
				k:=strings.ToLower(id)
				if c,ok:=out[k]; ok && c.ParentID=="" {c.ParentID=p;out[k]=c}
			}
		}
		err=rows.Err();rows.Close()
		if err!=nil {return nil,err}
	}
	for child,parent:=range sides {
		if c,ok:=out[child]; ok {c.ParentID,c.AgentKind=parent,"side_question";out[child]=c}
	}
	return out,nil
}

func readID(dbPath string) string {return strings.TrimSuffix(filepath.Base(dbPath),filepath.Ext(dbPath))}

// ReadLocal hydrates only one source. Tail mode is used by the status command.
func ReadLocal(ctx context.Context, c Summary, tail int, rejected *[]StepSlot) (Summary, []Step,error) {
	if c.File!="" {
		s,steps,err:=readConversation(ctx,c,tail,rejected)
		if err==nil && (len(steps)>0 || c.Transcript=="") {return s,steps,nil}
		if c.Transcript=="" {return s,steps,err}
		if rejected!=nil {*rejected=nil}
		c=s
	}
	if c.Transcript!="" {return readTranscript(ctx,c,tail)}
	return c,nil,os.ErrNotExist
}

func readConversation(ctx context.Context,c Summary,tail int,rejected *[]StepSlot) (Summary,[]Step,error) {
	db, err:=openReadOnly(c.File); if err!=nil {return c,nil,err}; defer db.Close()
	if c.ID=="" {c.ID=readID(c.File)}
	if tail==0 {
		var b []byte
		if db.QueryRowContext(ctx,"SELECT data FROM trajectory_metadata_blob WHERE id='main' LIMIT 1").Scan(&b)==nil {trajectoryProto(b,&c)}
		if db.QueryRowContext(ctx,"SELECT data FROM parent_references ORDER BY idx DESC LIMIT 1").Scan(&b)==nil {
			_ = wire(b,func(f wireField) {
				if f.num==6 && f.kind==2 && !strings.EqualFold(string(f.b),c.ID) {c.ForkID=string(f.b)}
			})
		}
		if c.NotIdle && c.Status!="CASCADE_RUN_STATUS_RUNNING" {readBackgroundTask(ctx,db,&c)}
	}
	limit:=tail
	if limit<=0 || limit>maxTrajectorySteps {limit=maxTrajectorySteps}
	genLimit:=max(32,limit*2)
	rows,err:=db.QueryContext(ctx,"SELECT data FROM gen_metadata ORDER BY idx DESC LIMIT ?",genLimit)
	gen:=make(map[int]*genMeta)
	var latestContext jsonx.Object
	if err==nil {
		for rows.Next() {
			var b []byte
			if rows.Scan(&b)!=nil {continue}
			g,err:=decodeGenerator(b,tail==0 && latestContext==nil)
			if err!=nil || g.origin!="" && !strings.EqualFold(g.origin,c.ID) {continue}
			if c.ParentID=="" {c.ParentID=g.parent}; if c.RootID=="" {c.RootID=g.root}
			if jsonx.Obj(g.Detail["contextBreakdown"])!=nil && latestContext==nil {latestContext=g.Detail}
			for _,idx:=range g.indices {if _,ok:=gen[idx];!ok {gen[idx]=&g}}
		}
		rows.Close()
	}
	// CASE avoids materializing heavy payloads for tool steps that cannot affect telemetry.
	rows,err=db.QueryContext(ctx,`SELECT idx,step_type,status,metadata,
		CASE WHEN step_type IN (14,15,17,127,132) THEN step_payload END
		FROM steps WHERE idx >= COALESCE((SELECT idx FROM steps ORDER BY idx DESC LIMIT 1 OFFSET ?), -1)
		ORDER BY idx`,limit-1)
	if err!=nil {return c,nil,err}; defer rows.Close()
	var steps []Step
	turn:=0
	var turnPrompt string
	var turnStart,turnMedia bool
	var pendingAnomaly jsonx.Object
	for rows.Next() {
		var idx,typ,status int
		var meta,data []byte
		if err:=rows.Scan(&idx,&typ,&status,&meta,&data); err!=nil {return c,nil,err}
		s:=Step{Index:idx, Detail:jsonx.Object{}, IdentityVersion:1}
		md,err:=decodeStepMeta(meta,&s)
		if err!=nil || md.origin!="" && !strings.EqualFold(md.origin,c.ID) {continue}
		prompt,subs:=decodeStepPayload(data,&s,tail==0)
		if len(subs)>0 && len(steps)>0 {
			last:=steps[len(steps)-1].Detail
			prev,_:=last["subagentCascadeIds"].([]string)
			last["subagentCascadeIds"]=append(prev,subs...)
		}
		if typ==14 {
			if len(steps)>0 {last:=&steps[len(steps)-1];last.Anomaly=mergeAnomalies(last.Anomaly,pendingAnomaly)}
			pendingAnomaly=nil
			turn++;turnPrompt=prompt;turnStart=true;turnMedia=jsonx.Bool(s.Detail["turnHasMedia"])
			c.TaskSteps=nil
			if !c.BackgroundTaskOnly {c.ActivityStarted,c.ActivityTool=s.Created,""}
			if c.Title=="" {c.Title=clip(prompt,240)}
		}
		if plan:=jsonx.Obj(s.Detail["taskSteps"]);plan!=nil {c.TaskSteps=plan;delete(s.Detail,"taskSteps")}
		if tool:=jsonx.Str(s.Detail["toolName"]);tool!="" && !c.BackgroundTaskOnly {c.ActivityTool=tool}
		if status==9 {c.Status="waiting"}
		if status==2 || status==8 {c.NotIdle=true}
		if status==3 && (typ==15 || typ==23) {c.NotIdle=false; if c.Status=="waiting" {c.Status=""}}
		// Generator records link to tool, status, and checkpoint rows too.
		// Only usage reported on the step itself (including its first retry)
		// is a billable model call. Error rows annotate a call instead.
		if !md.hasUsage || typ==17 {
			if typ==17 {pendingAnomaly=mergeAnomalies(pendingAnomaly,s.Anomaly)}
			if rejected!=nil && typ!=91 && !strings.Contains(jsonx.Str(s.Detail["toolName"]),"generate_image") {
				*rejected=append(*rejected,StepSlot{s.Index,s.Created})
			}
			continue
		}
		end:=md.finished
		if end==0 && status!=5 {end=md.completed}
		if status==0 || status==3 || status==5 {s.Flags|=Complete}
		switch status {case 6:s.Reason="canceled"; case 7:s.Reason="error"; case 12:s.Reason="interrupted"}
		if typ==23 {s.Flags|=Compaction}
		if typ==91 {s.Flags|=ImageGen}
		g:=gen[s.Index]
		if g!=nil {
			if s.Model=="" {s.Model,s.ModelSource=g.Model,jsonx.First(g.ModelSource,"chat.model")}
			s.ResponseModel,s.Provider,s.Display=g.ResponseModel,jsonx.First(s.Provider,g.Provider),g.Display
			if s.Thinking==0 {s.Thinking=g.Thinking}
			if s.Response==0 {s.Response=g.Response}
			s.TTFT=g.TTFT
			maps.Copy(s.Detail,g.Detail)
			if s.Anomaly==nil {s.Anomaly=maps.Clone(g.Anomaly)}
		}
		// Merge pending errors first so shared generator annotations remain
		// read-only for other steps linked to the same generator record.
		s.Anomaly=mergeAnomalies(pendingAnomaly,s.Anomaly)
		pendingAnomaly=nil
		s.Detail["turnIndex"],s.Detail["isTurnStart"]=turn,turnStart
		if turnStart {
			s.Detail["turnPrompt"],s.Detail["turnPromptClean"]=turnPrompt,turnPrompt
			s.Detail["turnHasMedia"],s.Detail["turnMediaOnly"]=turnMedia,turnMedia&&turnPrompt==""
		}
		turnStart=false
		if md.finished!=0 {s.Detail["finishedGeneratingAt"]=time.Unix(0,md.finished).UTC().Format(time.RFC3339Nano)}
		if md.completed!=0 {s.Detail["completedAt"]=time.Unix(0,md.completed).UTC().Format(time.RFC3339Nano)}
		setTiming(&s,float64(end-md.created)/1e9)
		steps=append(steps,s)
	}
	if len(steps)>0 {
		last:=&steps[len(steps)-1]
		last.Anomaly=mergeAnomalies(last.Anomaly,pendingAnomaly)
	}
	for i:=range steps {steps[i].Detail["isLatestTurn"]=jsonx.Int(steps[i].Detail["turnIndex"])==int64(turn)}
	if len(steps)>0 && latestContext!=nil {
		latest:=&steps[len(steps)-1]
		if latest.Detail["contextBreakdown"]==nil {latest.Detail["contextBreakdown"]=latestContext["contextBreakdown"]}
	}
	if c.Count==0 && tail==0 {c.Count=len(steps)}
	if c.BackgroundTaskOnly {c.NotIdle,c.Status=true,"CASCADE_RUN_STATUS_RUNNING"}
	return c,steps,rows.Err()
}

func readBackgroundTask(ctx context.Context,db *sql.DB,c *Summary) {
	rows,err:=db.QueryContext(ctx,`SELECT metadata, task_details FROM steps
		WHERE status IN (1,2,8,9,11) AND length(task_details)>0 ORDER BY idx DESC`)
	if err!=nil {return} // Older trajectory schemas have no task_details column.
	defer rows.Close()
	for rows.Next() {
		var meta,data []byte
		if rows.Scan(&meta,&data)!=nil {return}
		var args []byte
		var tool,origin string
		_ = wire(meta,func(f wireField){
			if f.num==4 && f.kind==2 {tool,args=decodeToolCall(f.b)}
			if f.num==20 && f.kind==2 {
				_ = wire(f.b,func(x wireField){if x.num==4 && x.kind==2 {origin=string(x.b)}})
			}
		})
		if origin!="" && !strings.EqualFold(origin,c.ID) {continue}
		if m:=jsonx.Obj(parseTaskArgs(string(args)));m["IsDaemon"]==true || m["isDaemon"]==true {continue}
		var title,description,id string
		var started int64
		_ = wire(data,func(f wireField){
			if f.kind!=2 {return}
			switch f.num {
			case 1:id=string(f.b)
			case 4:description=clip(string(f.b),160)
			case 7:title=clip(string(f.b),120)
			case 8:started=timestamp(f.b)
			}
		})
		if id=="" && title=="" && description=="" && started==0 {continue}
		c.BackgroundTaskOnly,c.ActivityTool,c.ActivityDetail,c.ActivityStarted=true,tool,jsonx.First(title,description),started
		return
	}
}

func readTranscript(ctx context.Context,c Summary,tail int) (Summary,[]Step,error) {
	f,err:=os.Open(c.Transcript); if err!=nil {return c,nil,err}; defer f.Close()
	scan:=bufio.NewScanner(io.LimitReader(f,24<<20))
	scan.Buffer(make([]byte,16<<10),2<<20)
	n:=maxTrajectorySteps; if tail>0 {n=min(n,tail)}
	steps:=make([]Step,0,min(64,n))
	at,turn:=0,0
	var prompt string
	turnStart:=false
	for row:=0;scan.Scan();row++ {
		if ctx.Err()!=nil {return c,nil,ctx.Err()}
		var v jsonx.Object
		if json.Unmarshal(scan.Bytes(),&v)!=nil {continue}
		typ:=strings.ToUpper(jsonx.Str(v["type"]))
		if strings.Contains(typ,"USER_INPUT") || typ=="USER" {
			prompt=clip(jsonx.First(v["content"],v["query"],jsonx.Obj(v["userInput"])["query"]),8000)
			turn++;turnStart=true
			c.TaskSteps,c.ActivityTool,c.ActivityStarted=nil,"",jsonx.Millis(jsonx.First(v["created_at"],v["createdAt"],jsonx.Obj(v["metadata"])["createdAt"]))
			if c.Title=="" {c.Title=clip(prompt,240)}
		}
		if plan:=rpcTaskProgress(v);plan!=nil {c.TaskSteps=plan}
		if v["input_tokens"]==nil && v["cache_read_tokens"]==nil && v["output_tokens"]==nil {
			if jsonx.Obj(v["metadata"])!=nil {if s,ok:=NormalizeRPCStep(v,nil,row);ok {appendRing(&steps,&at,n,s)}}
			continue
		}
		s:=Step{Index:row, Created:jsonx.Millis(jsonx.First(v["created_at"],v["createdAt"])),
			Model:jsonx.First(v["model"],v["generator_model"]),ResponseModel:jsonx.Str(v["response_model"]),Provider:jsonx.Str(v["api_provider"]),
			Display:jsonx.Str(v["model_display_name"]),IdentityVersion:1,
			Input:jsonx.Int(v["input_tokens"]),Cached:jsonx.Int(v["cache_read_tokens"]),Output:jsonx.Int(v["output_tokens"]),
			Thinking:jsonx.Int(v["thinking_tokens"]),Response:jsonx.Int(v["response_tokens"]),
			TTFT:optional(v["ttft_sec"]),Detail:jsonx.Object{"turnIndex":turn,"turnPrompt":prompt,"turnPromptClean":prompt,"isTurnStart":turnStart}}
		turnStart=false
		if v["step_index"]!=nil {s.Index=int(jsonx.Int(v["step_index"]))}
		st:=strings.ToUpper(jsonx.Str(v["status"]))
		if !strings.Contains(st,"CANCEL") && !strings.Contains(st,"ERROR") && !strings.Contains(st,"INTERRUPT") {s.Flags|=Complete}
		if strings.Contains(typ,"CHECKPOINT") {s.Flags|=Compaction}
		if strings.TrimSpace(jsonx.Str(v["content"]))!="" {s.Flags|=Visible}
		if len(jsonx.Arr(v["tool_calls"]))>0 {s.Flags|=ToolCalls}
		Timing(&s,jsonx.Millis(jsonx.First(v["finished_generating_at"],v["finishedGeneratingAt"],v["completed_at"],v["completedAt"])))
		appendRing(&steps,&at,n,s)
	}
	if err:=scan.Err();err!=nil && len(steps)==0 {return c,nil,err}
	if at>0 && len(steps)==n {slices.Reverse(steps[:at]); slices.Reverse(steps[at:]); slices.Reverse(steps)}
	if len(steps)==0 {return c,nil,errors.New("no telemetry in transcript")}
	return c,steps,nil
}

func appendRing(rows *[]Step,at *int,limit int,s Step) {
	if len(*rows)<limit {*rows=append(*rows,s);return}
	(*rows)[*at]=s
	*at=(*at+1)%limit
}
