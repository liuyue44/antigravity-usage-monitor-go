// Package ledger implements the shared trajectory_store.sqlite format.
package ledger

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
	"usage-monitor/internal/jsonx"
)

const Schema = `
CREATE TABLE IF NOT EXISTS ledger_meta (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS conversations (
  cascade_id TEXT PRIMARY KEY,
  lower_id TEXT NOT NULL UNIQUE,
  is_archived INTEGER NOT NULL DEFAULT 0,
  step_count INTEGER NOT NULL DEFAULT 0,
  write_seq INTEGER NOT NULL DEFAULT 0,
  updated_at_ms INTEGER NOT NULL DEFAULT 0,
  meta_json TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_conv_write_seq ON conversations(write_seq);
CREATE INDEX IF NOT EXISTS idx_conv_updated ON conversations(updated_at_ms);
CREATE TABLE IF NOT EXISTS steps (
  cascade_id TEXT NOT NULL,
  pos INTEGER NOT NULL,
  accounting_json TEXT NOT NULL,
  detail_json TEXT,
  PRIMARY KEY (cascade_id, pos)
);
INSERT OR IGNORE INTO ledger_meta(key, value) VALUES
  ('schema_version','1'), ('ledger_epoch','1'), ('last_write_seq','0');
`

const MeasurementVersion = 4

// Version Go source signatures independently of the shared Node ledger schema.
const StepSourceVersion = "model-calls-v2:"

func NeedsStepRepair(signature string) bool {
	return signature != "" && !strings.HasPrefix(signature, StepSourceVersion)
}

type StepSlot struct {
	Index int
	Created int64
}

type Summary struct {
	ID, ParentID, RootID, ForkID, Title, Source, Status, Account, Workspace, AgentName, AgentKind string
	File, Transcript, Signature string
	Modified, Created, Seq int64
	FileModified int64 `json:"-"` // DB/WAL mtime, separate from the host summary.
	Count, Ordinal int
	Archived, NotIdle, Killed bool
	BackgroundTaskOnly bool
	ActivityStarted int64
	ActivityTool, ActivityDetail string
	TaskSteps jsonx.Object
}

func (s Summary) Running() bool {
	return !s.Killed && !s.Archived && (s.NotIdle || s.Status == "CASCADE_RUN_STATUS_RUNNING" ||
		s.Status == "CASCADE_RUN_STATUS_BUSY" || s.Status == "CASCADE_RUN_STATUS_CANCELING" ||
		s.Status == "running" || s.Status == "busy" || s.Status == "waiting")
}

type Step struct {
	Index int
	Created int64
	Flags uint8
	Model, ResponseModel, Provider, Display, ModelSource, Reason, Account string
	IdentityVersion any
	Input, Cached, Output, Thinking, Response int64
	Duration, TPS, TTFT *float64
	Measurement int
	Anomaly, Detail jsonx.Object
}

const (
	Compaction uint8 = 1 << iota
	ImageGen
	Complete
	SpeedEligible
	Visible
	ToolCalls
	Reverted
)

func (s Step) Has(f uint8) bool { return s.Flags & f != 0 }

func split(s Step) ([]byte, []byte, error) {
	var reason, owner, ver any
	if s.Reason != "" { reason = s.Reason }
	if s.Account != "" { owner = s.Account }
	if s.Measurement != 0 { ver = s.Measurement }
	a, err := json.Marshal([21]any{s.Index,s.Created,s.Flags,s.Model,s.ResponseModel,s.Provider,s.Display,s.ModelSource,
		s.IdentityVersion,s.Input,s.Cached,s.Output,s.Thinking,s.Response,s.Duration,s.TPS,s.TTFT,reason,ver,owner,s.Anomaly})
	if err != nil || len(s.Detail) == 0 { return a,nil,err }
	d,err := json.Marshal(s.Detail)
	return a,d,err
}

func optional(v any) *float64 {
	n,ok := jsonx.Number(v); if !ok { return nil }; return &n
}

func unpack(a, detail []byte) (Step,error) {
	var s Step
	if len(a) == 0 { return s, errors.New("empty accounting tuple") }
	if a[0] == '{' {
		if err := json.Unmarshal(a,&s.Detail); err != nil { return s,err }
		s = FromObject(s.Detail)
	} else {
		var x [21]any
		if err := json.Unmarshal(a,&x); err != nil { return s,err }
		s.Index,s.Created,s.Flags = int(jsonx.Int(x[0])), jsonx.Int(x[1]), uint8(jsonx.Int(x[2]))
		s.Model,s.ResponseModel,s.Provider,s.Display,s.ModelSource = jsonx.Str(x[3]),jsonx.Str(x[4]),jsonx.Str(x[5]),jsonx.Str(x[6]),jsonx.Str(x[7])
		s.IdentityVersion,s.Input,s.Cached,s.Output,s.Thinking,s.Response = x[8],jsonx.Int(x[9]),jsonx.Int(x[10]),jsonx.Int(x[11]),jsonx.Int(x[12]),jsonx.Int(x[13])
		s.Duration,s.TPS,s.TTFT = optional(x[14]),optional(x[15]),optional(x[16])
		s.Reason,s.Measurement,s.Account,s.Anomaly = jsonx.Str(x[17]),int(jsonx.Int(x[18])),jsonx.Str(x[19]),jsonx.Obj(x[20])
	}
	if len(detail) > 0 { return s,json.Unmarshal(detail,&s.Detail) }
	return s,nil
}

func FromObject(v jsonx.Object) Step {
	s := Step{Index:int(jsonx.Int(v["stepIndex"])), Created:jsonx.Int(v["createdAtMs"]),
		Model:jsonx.Str(v["modelKey"]), ResponseModel:jsonx.Str(v["responseModel"]), Provider:jsonx.Str(v["apiProvider"]),
		Display:jsonx.Str(v["modelDisplayName"]), ModelSource:jsonx.Str(v["modelSource"]), IdentityVersion:v["modelIdentityVersion"],
		Input:jsonx.Int(v["inputTokens"]), Cached:jsonx.Int(v["cacheReadTokens"]), Output:jsonx.Int(v["outputTokens"]),
		Thinking:jsonx.Int(v["thinkingTokens"]), Response:jsonx.Int(v["responseTokens"]), Duration:optional(v["totalDurationSec"]),
		TPS:optional(v["totalTokPerSec"]), TTFT:optional(v["nativeTtftSec"]), Reason:jsonx.Str(v["speedReason"]),
		Measurement:int(jsonx.Int(v["measurementVersion"])), Account:jsonx.Str(v["accountName"]), Anomaly:jsonx.Obj(v["anomaly"]), Detail:v,
	}
	if v["responseTokens"] == nil { s.Response = max(0,s.Output-s.Thinking) }
	for i,k := range []string{"isCompactionStep","isImageGenStep","isComplete","speedSampleEligible","hasVisibleText","hasToolCalls","isReverted"} {
		if jsonx.Bool(v[k]) { s.Flags |= 1 << i }
	}
	return s
}

type Store struct { db *sql.DB }

func sqliteOpen(path, query string) (*sql.DB,error) {
	path,err := filepath.Abs(path)
	if err != nil { return nil,err }
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path,"/") { path = "/" + path }
	u := url.URL{Scheme:"file",Path:path,RawQuery:query}
	db,err := sql.Open("sqlite",u.String())
	if err == nil { db.SetMaxOpenConns(1); db.SetMaxIdleConns(1) }
	return db,err
}

func Open(ctx context.Context, path string) (*Store,error) {
	if err := os.MkdirAll(filepath.Dir(path),0700); err != nil { return nil,err }
	db,err := sqliteOpen(path,"_pragma=busy_timeout(2500)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=cache_size(-2048)&_txlock=immediate")
	if err != nil { return nil,err }
	if _,err = db.ExecContext(ctx,Schema); err != nil { db.Close(); return nil,err }
	return &Store{db},nil
}

func openReadOnly(path string) (*sql.DB,error) {
	return sqliteOpen(path,"mode=ro&_pragma=busy_timeout(400)&_pragma=query_only(1)&_pragma=cache_size(-512)")
}

func (l *Store) Close() error { return l.db.Close() }

func (l *Store) Revision(ctx context.Context) int64 {
	var seq int64
	_ = l.db.QueryRowContext(ctx,"SELECT CAST(value AS INTEGER) FROM ledger_meta WHERE key='last_write_seq'").Scan(&seq)
	return seq
}

func (l *Store) Summaries(ctx context.Context) ([]Summary,error) {
	rows,err := l.db.QueryContext(ctx,"SELECT cascade_id,is_archived,step_count,write_seq,updated_at_ms,meta_json FROM conversations ORDER BY updated_at_ms DESC")
	if err != nil { return nil,err }; defer rows.Close()
	out := make([]Summary,0)
	for rows.Next() {
		var s Summary
		var b []byte
		if err := rows.Scan(&s.ID,&s.Archived,&s.Count,&s.Seq,&s.Modified,&b); err != nil { return nil,err }
		var m jsonx.Object
		if json.Unmarshal(b,&m) == nil { s.readMeta(m) }
		out = append(out,s)
	}
	return out,rows.Err()
}

func (s *Summary) readMeta(m jsonx.Object) {
	if n := jsonx.Int(m["lastModifiedMs"]); n > 0 { s.Modified = n }
	s.Created = jsonx.Millis(m["createdAtMs"])
	s.Title,s.ParentID,s.RootID = jsonx.Str(m["title"]),jsonx.First(m["parentConversationId"],m["parentCascadeId"]),jsonx.First(m["rootConversationId"],m["rootCascadeId"])
	s.ForkID=jsonx.Str(m["forkParentConversationId"])
	s.Source,s.Status,s.Account,s.Workspace = jsonx.Str(m["appSource"]),jsonx.Str(m["status"]),jsonx.Str(m["accountName"]),jsonx.Str(m["workspaceUri"])
	s.AgentKind,s.AgentName,s.Ordinal = jsonx.Str(m["agentKind"]),jsonx.First(m["agentName"],m["customRole"],m["agentCustomRole"]),int(jsonx.Int(m["agentOrdinal"]))
	s.NotIdle,s.Killed,s.Signature = jsonx.Bool(m["notFullyIdle"]),jsonx.Bool(m["killed"]),jsonx.Str(m["goSourceSig"])
	s.BackgroundTaskOnly=jsonx.Bool(m["isBackgroundTaskOnly"])
	s.ActivityStarted,s.ActivityTool,s.ActivityDetail=jsonx.Int(m["goActivityStarted"]),jsonx.Str(m["goActivityTool"]),jsonx.Str(m["goActivityDetail"])
	s.TaskSteps=jsonx.Obj(m["goTaskSteps"])
}

func (l *Store) Walk(ctx context.Context, id string, details bool, visit func(string,Step)) error {
	tail:=0
	if details {tail=-1}
	return l.walk(ctx,id,tail,visit)
}

func (l *Store) WalkTailDetails(ctx context.Context,id string,tail int,visit func(string,Step)) error {
	return l.walk(ctx,id,tail,visit)
}

func (l *Store) walk(ctx context.Context, id string, tail int, visit func(string,Step)) error {
	query := "SELECT s.cascade_id,s.accounting_json,NULL FROM steps s"
	var args []any
	if tail<0 {query="SELECT s.cascade_id,s.accounting_json,s.detail_json FROM steps s"}
	if id!="" && tail>0 {
		query="SELECT s.cascade_id,s.accounting_json,CASE WHEN s.pos>=c.step_count-? THEN COALESCE(s.detail_json,'{}') END FROM steps s"
		args=append(args,tail)
	}
	if id != "" {
		query += " JOIN conversations c ON c.cascade_id=s.cascade_id WHERE c.lower_id=? ORDER BY s.pos"
		args = append(args,strings.ToLower(id))
	} else {
		query += " ORDER BY s.cascade_id,s.pos"
	}
	rows,err := l.db.QueryContext(ctx,query,args...)
	if err != nil { return err }; defer rows.Close()
	for rows.Next() {
		var id string
		var a,d []byte
		if err := rows.Scan(&id,&a,&d); err != nil { return err }
		if s,err := unpack(a,d); err == nil { visit(id,s) }
	}
	return rows.Err()
}

func (l *Store) Steps(ctx context.Context, id string) ([]Step,error) {
	out := make([]Step,0)
	err := l.Walk(ctx,id,true,func(_ string,s Step){out=append(out,s)})
	return out,err
}

// Put merges fields owned by Go into existing metadata. It retains reverted
// or host-trimmed steps and never restores prompt details to a redacted entry.
func (l *Store) Put(ctx context.Context, c Summary, steps []Step) error {
	_,err := l.PutSource(ctx,&c,steps,nil,false)
	return err
}

// PutSource records the new sequence in source only if the transaction commits a change.
func (l *Store) PutSource(ctx context.Context,source *Summary,steps []Step,rejected []StepSlot,force bool) (bool,error) {
	c := *source
	tx,err := l.db.BeginTx(ctx,nil)
	if err != nil { return false,err }; defer tx.Rollback()
	lower := strings.ToLower(c.ID)
	var oldID string
	var old []byte
	var archived bool
	var oldCount int
	err = tx.QueryRowContext(ctx,"SELECT cascade_id,is_archived,step_count,meta_json FROM conversations WHERE lower_id=?",lower).Scan(&oldID,&archived,&oldCount,&old)
	if err != nil && !errors.Is(err,sql.ErrNoRows) { return false,err }
	if archived { return false,nil }
	m := make(map[string]json.RawMessage)
	if len(old) != 0 { if err := json.Unmarshal(old,&m); err != nil { return false,err } }
	if m == nil { m = make(map[string]json.RawMessage) }
	if len(oldID) != 0 { c.ID = oldID }
	var previous string
	_ = json.Unmarshal(m["goSourceSig"],&previous)
	if !force && c.Signature != "" && c.Signature == previous { return false,nil }
	var discard map[StepSlot]bool
	if NeedsStepRepair(previous) && len(rejected)>0 {
		discard=make(map[StepSlot]bool,len(rejected))
		for _,slot:=range rejected {discard[slot]=true}
		for _,s:=range steps {delete(discard,StepSlot{s.Index,s.Created})}
	}
	metaChanged:=oldID==""
	for k,v := range (jsonx.Object{"title":c.Title,"parentConversationId":c.ParentID,"rootConversationId":c.RootID,"forkParentConversationId":c.ForkID,
		"createdAtMs":c.Created,"appSource":c.Source,"workspaceUri":c.Workspace,"accountName":c.Account,
		"agentName":c.AgentName,"agentKind":c.AgentKind,"agentOrdinal":c.Ordinal,"status":c.Status,"notFullyIdle":c.NotIdle,"killed":c.Killed,
		"archived":c.Archived,"isBackgroundTaskOnly":c.BackgroundTaskOnly,"goActivityStarted":c.ActivityStarted,
		"goTaskSteps":c.TaskSteps}) {
		if v == "" && len(m[k]) != 0 { continue }
		value,_:=json.Marshal(v)
		if k=="goTaskSteps" && len(m[k])==0 && c.TaskSteps==nil || k=="goActivityStarted" && len(m[k])==0 && c.ActivityStarted==0 || k=="isBackgroundTaskOnly" && len(m[k])==0 && !c.BackgroundTaskOnly {continue}
		metaChanged=metaChanged || !bytes.Equal(m[k],value)
		m[k]=value
	}
	for k,v:=range map[string]string{"goActivityTool":c.ActivityTool,"goActivityDetail":c.ActivityDetail} {
		if len(m[k])==0 && v=="" {continue}
		value,_:=json.Marshal(v)
		metaChanged=metaChanged || !bytes.Equal(m[k],value)
		m[k]=value
	}
	type previousStep struct { pos int; account string }
	history:=make(map[StepSlot]previousStep,oldCount)
	first:=make(map[int]previousStep,oldCount)
	var pruned []int
	next:=oldCount
	rows,err := tx.QueryContext(ctx,"SELECT pos,accounting_json FROM steps WHERE cascade_id=? ORDER BY pos",c.ID)
	if err != nil { return false,err }
	for rows.Next() {
		var pos int; var a []byte
		if err = rows.Scan(&pos,&a); err != nil { rows.Close(); return false,err }
		next=max(next,pos+1)
		if s,e := unpack(a,nil); e == nil {
			slot:=StepSlot{s.Index,s.Created}
			if discard[slot] && !s.Has(Reverted) {
				pruned=append(pruned,pos)
				continue
			}
			p:=previousStep{pos,s.Account}
			history[slot]=p
			if _,ok:=first[s.Index];!ok {first[s.Index]=p}
		}
	}
	if err = rows.Err(); err != nil { rows.Close(); return false,err }; rows.Close()
	stepsChanged:=false
	for _,s := range steps {
		p,ok:=history[StepSlot{s.Index,s.Created}]
		if !ok {
			if s.Created==0 {p,ok=first[s.Index]} else {p,ok=history[StepSlot{s.Index,0}]}
		}
		pos:=p.pos
		if !ok {pos=next;next++}
		if s.Account=="" {s.Account=p.account}
		a,d,err := split(s)
		if err != nil { return false,err }
		var detail any
		if len(d) != 0 { detail = string(d) }
		result,err := tx.ExecContext(ctx,`INSERT INTO steps(cascade_id,pos,accounting_json,detail_json) VALUES(?,?,?,?)
			ON CONFLICT(cascade_id,pos) DO UPDATE SET accounting_json=excluded.accounting_json,
			detail_json=CASE WHEN excluded.detail_json IS NULL THEN steps.detail_json
				WHEN json_valid(steps.detail_json) THEN json_patch(steps.detail_json,excluded.detail_json)
				ELSE excluded.detail_json END
			WHERE steps.accounting_json IS NOT excluded.accounting_json OR (excluded.detail_json IS NOT NULL AND
				excluded.detail_json IS NOT steps.detail_json AND
				steps.detail_json IS NOT CASE WHEN json_valid(steps.detail_json) THEN json_patch(steps.detail_json,excluded.detail_json)
				ELSE excluded.detail_json END)`,c.ID,pos,string(a),detail)
		if err != nil { return false,err }
		n,_:=result.RowsAffected()
		stepsChanged=stepsChanged || n>0
	}
	if len(pruned)>0 {
		for _,pos:=range pruned {
			if _,err:=tx.ExecContext(ctx,"DELETE FROM steps WHERE cascade_id=? AND pos=?",c.ID,pos);err!=nil {return false,err}
		}
		// Move positions out of the way before compacting, so the shared
		// primary key never clashes and step_count remains the row count.
		if _,err:=tx.ExecContext(ctx,"UPDATE steps SET pos=-pos-1 WHERE cascade_id=?",c.ID);err!=nil {return false,err}
		if _,err:=tx.ExecContext(ctx,`WITH positions AS MATERIALIZED (
			SELECT pos AS old_pos, row_number() OVER (ORDER BY pos DESC)-1 AS new_pos FROM steps WHERE cascade_id=?
		)
		UPDATE steps AS s SET pos=p.new_pos FROM positions AS p WHERE s.cascade_id=? AND s.pos=p.old_pos`,c.ID,c.ID);err!=nil {return false,err}
		if err:=tx.QueryRowContext(ctx,"SELECT count(*) FROM steps WHERE cascade_id=?",c.ID).Scan(&next);err!=nil {return false,err}
	}
	// A WAL checkpoint or host maintenance can change the source stamp
	// without changing the conversation. Only meaningful changes advance the ledger.
	if !metaChanged && !stepsChanged && len(pruned)==0 && next==oldCount && !NeedsStepRepair(previous) {return false,nil}
	m["lastModifiedMs"],_ = json.Marshal(c.Modified)
	m["goSourceSig"],_ = json.Marshal(c.Signature)
	b,err := json.Marshal(m)
	if err != nil { return false,err }
	var seq int64
	if err := tx.QueryRowContext(ctx,"UPDATE ledger_meta SET value=CAST(value AS INTEGER)+1 WHERE key='last_write_seq' RETURNING value").Scan(&seq); err != nil { return false,err }
	if _,err := tx.ExecContext(ctx,`INSERT INTO conversations(cascade_id,lower_id,is_archived,step_count,write_seq,updated_at_ms,meta_json)
		VALUES(?,?,?,?,?,?,?) ON CONFLICT(lower_id) DO UPDATE SET is_archived=excluded.is_archived,step_count=excluded.step_count,
		write_seq=excluded.write_seq,updated_at_ms=excluded.updated_at_ms,meta_json=excluded.meta_json`,
		c.ID,lower,c.Archived,next,seq,time.Now().UnixMilli(),string(b)); err != nil { return false,err }
	if err:=tx.Commit();err!=nil {return false,err}
	source.Seq=seq
	return true,nil
}
