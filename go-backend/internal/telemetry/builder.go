package telemetry

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/lease"
	"usage-monitor/internal/ledger"
	"usage-monitor/internal/ls"
	"usage-monitor/internal/paths"
	"usage-monitor/internal/settings"
)

type Options struct {
	Conversation, Scope, Range, Pool, Details, StepRevision string
	Start,End int64
	Force,HasStepRevision bool
}

func Parse(v obj) Options {
	o:=Options{Conversation:jsonx.First(v["conversationId"],os.Getenv("ANTIGRAVITY_CONVERSATION_ID")),
		Scope:jsonx.Str(v["scope"]),Range:jsonx.Str(v["range"]),Pool:jsonx.Str(v["pool"]),Details:jsonx.Str(v["stepDetails"]),
		Start:min(8640000000000000,max(0,jsonx.Int(v["startMs"]))),End:min(8640000000000000,max(0,jsonx.Int(v["endMs"]))),Force:v["force"]=="1" || v["force"]==true}
	o.StepRevision,o.HasStepRevision=v["stepRevision"].(string)
	if !ledger.SafeID(o.Conversation) {o.Conversation=""}
	if !slices.Contains([]string{"capsule","conversation","consumption","consumption-presets"},o.Scope) || o.Force && o.Scope=="capsule" {o.Scope=""}
	if len(o.Pool)>48 {o.Pool=o.Pool[:48]}
	return o
}

type liveState struct {
	user, summaries, quota, contextModels, availableModels obj
	at, quotaAt, quotaAttempt, modelsAt time.Time
	account string
	quotaError string
}

type Builder struct {
	Paths paths.Paths
	Settings *settings.Store
	LS *ls.Client
	mu sync.Mutex
	local ledger.Local
	store *ledger.Store
	live liveState
	catalog *settings.Catalog
	catalogSig string
	bundle string
	bundleAt time.Time
	ledgerIndex map[string]ledger.Summary
	indexRevision int64
	rebuild map[string]bool
	rebuildTotal int
	rebuildTime int64
	lastHistory int64
	accountError string
	cloudError,fxError string
	poolUse map[string][2]totals
	poolUseAccount string
}

func New(p paths.Paths,s *settings.Store,c *ls.Client) *Builder {
	return &Builder{Paths:p,Settings:s,LS:c,local:ledger.Local{Roots:p.Products}}
}

func (b *Builder) Close() error {
	b.mu.Lock();defer b.mu.Unlock()
	if b.store==nil {return nil}
	err:=b.store.Close();b.store=nil
	return err
}

func (b *Builder) Invalidate() {
	b.mu.Lock();defer b.mu.Unlock()
	b.local.Invalidate()
	b.Settings.Invalidate()
	b.LS.Invalidate()
	b.live=liveState{}
	b.ledgerIndex,b.catalog=nil,nil
	b.bundleAt=time.Time{}
	b.lastHistory=0
	b.poolUse=nil
}

func (b *Builder) SyncResult(source string,err error) {
	b.mu.Lock();defer b.mu.Unlock()
	var message string;if err!=nil {message=err.Error()}
	if source=="cloud" {b.cloudError=message;b.catalog=nil} else {b.fxError=message}
}

func (b *Builder) pricing() *settings.Catalog {
	sig:=""
	for _,p:=range []string{b.Paths.Plugin+"/pricing-catalog.json",b.Paths.File(settings.RemotePricing)} {
		if st,e:=os.Stat(p);e==nil {sig+=fmt.Sprintf("%d:%d;",st.ModTime().UnixNano(),st.Size())}
	}
	if b.catalog==nil || sig!=b.catalogSig {b.catalog,b.catalogSig=settings.ReadCatalog(b.Paths),sig}
	return b.catalog
}

func (b *Builder) refreshLive(ctx context.Context,force,haveLocal bool,now time.Time) {
	l:=&b.live
	if !force && now.Sub(l.at)<6*time.Second {return}
	l.at=now
	out,err:=b.LS.Call(ctx,"GetUserStatus",nil)
	if err!=nil {
		if l.user!=nil {b.accountError=err.Error()}
		return
	}
	b.accountError=""
	l.user=jsonx.Obj(out["userStatus"])
	if l.user==nil && (out["email"]!=nil || out["name"]!=nil) {l.user=out}
	id:=jsonx.First(l.user["email"],l.user["name"])
	if id!=l.account {
		l.account=id;l.quota,l.quotaError,l.quotaAt,l.quotaAttempt=nil,"",time.Time{},time.Time{}
	}
	if !haveLocal || force {
		if v,e:=b.LS.Call(ctx,"GetAllCascadeTrajectories",nil);e==nil {l.summaries=jsonx.Obj(v["trajectorySummaries"])}
	}
	if l.user!=nil && id!="" && (force || now.Sub(l.quotaAttempt)>=10*time.Second) {
		l.quotaAttempt=now
		if v,e:=b.LS.Call(ctx,"RetrieveUserQuotaSummary",obj{"forceRefresh":true});e==nil {
			l.quota=jsonx.Obj(v["response"]);if l.quota==nil {l.quota=v}
			l.quotaError="";l.quotaAt=now
		} else {l.quotaError=e.Error()}
	}
	if l.user!=nil && (force || now.Sub(l.modelsAt)>5*time.Minute) {
		l.modelsAt=now
		if v,e:=b.LS.Call(ctx,"GetCommandModelConfigs",nil);e==nil {l.contextModels=v}
		modelCtx,cancel:=context.WithTimeout(ctx,1500*time.Millisecond)
		if v,e:=b.LS.Call(modelCtx,"GetAvailableModels",nil);e==nil {
			l.availableModels=jsonx.Obj(jsonx.Obj(v["response"])["models"])
			if l.availableModels==nil {l.availableModels=jsonx.Obj(v["models"])}
		}
		cancel()
	}
}

func rpcSummary(id string,v obj) ledger.Summary {
	ann:=jsonx.Obj(v["annotations"])
	m:=jsonx.Obj(v["trajectoryMetadata"])
	w:=jsonx.Arr(v["workspaceUris"])
	workspace:=jsonx.Str(v["workspaceUri"]);if workspace=="" && len(w)>0 {workspace=jsonx.Str(w[0])}
	return ledger.Summary{ID:id,Title:jsonx.First(ann["title"],v["title"],v["summary"]),Source:"standalone",Status:jsonx.Str(v["status"]),
		ParentID:jsonx.First(m["parentConversationId"],v["parentConversationId"]),RootID:jsonx.First(m["rootConversationId"],v["rootConversationId"]),
		Created:jsonx.Millis(v["createdTime"]),Modified:jsonx.Millis(v["lastModifiedTime"]),Count:int(jsonx.Int(v["stepCount"])),
		Workspace:workspace,AgentName:jsonx.First(jsonx.Obj(m["subagentSpec"])["role"],jsonx.Obj(m["agentScript"])["name"]),
		Archived:jsonx.Bool(ann["archived"]),NotIdle:jsonx.Bool(v["notFullyIdle"]),Killed:jsonx.Bool(v["killed"])}
}

func mergeSummary(current, old ledger.Summary) ledger.Summary {
	if current.ID=="" {return old}
	current.Account=jsonx.First(current.Account,old.Account)
	current.Title=jsonx.First(current.Title,old.Title)
	current.Source=jsonx.First(current.Source,old.Source)
	current.Workspace=jsonx.First(current.Workspace,old.Workspace)
	current.ParentID=jsonx.First(current.ParentID,old.ParentID)
	current.RootID=jsonx.First(current.RootID,old.RootID)
	current.ForkID=jsonx.First(current.ForkID,old.ForkID)
	current.AgentName=jsonx.First(current.AgentName,old.AgentName)
	current.AgentKind=jsonx.First(current.AgentKind,old.AgentKind)
	if current.Ordinal==0 {current.Ordinal=old.Ordinal}
	current.Modified=max(current.Modified,old.Modified)
	if current.Created==0 {current.Created=old.Created}
	if current.Count==0 {current.Count=old.Count}
	current.Archived=current.Archived||old.Archived
	return current
}

func (b *Builder) ledgerSummaries(ctx context.Context) (map[string]ledger.Summary,int64,error) {
	if b.store==nil {
		var err error
		b.store,err=ledger.Open(ctx,b.Paths.File("trajectory_store.sqlite"))
		if err!=nil {return nil,0,err}
	}
	seq:=b.store.Revision(ctx)
	if b.ledgerIndex==nil || b.indexRevision!=seq {
		s,err:=b.store.Summaries(ctx);if err!=nil {return nil,0,err}
		b.ledgerIndex=make(map[string]ledger.Summary,len(s))
		for _,c:=range s {b.ledgerIndex[strings.ToLower(c.ID)]=c}
		b.indexRevision=seq
	}
	return maps.Clone(b.ledgerIndex),seq,nil
}

func combineIndex(disk,db map[string]ledger.Summary,remote obj) map[string]ledger.Summary {
	index:=make(map[string]ledger.Summary,len(disk)+len(db))
	for id,c:=range db {
		// A persisted "running" state does not imply a running host after restart.
		c.NotIdle,c.Status=false,""
		index[id]=c
	}
	for id,s:=range disk {index[id]=mergeSummary(s,index[id])}
	for id,v:=range remote {
		if !ledger.SafeID(id) {continue}; key:=strings.ToLower(id)
		old:=index[key];c:=rpcSummary(id,jsonx.Obj(v))
		if old.File!="" || old.Transcript!="" {c.File,c.Transcript,c.Signature,c.Source=old.File,old.Transcript,old.Signature,old.Source}
		if c.Modified>=old.Modified || c.Running() || old.ID=="" {index[key]=mergeSummary(c,old)}
	}
	return index
}

func rootMap(index map[string]ledger.Summary) map[string]string {
	out:=make(map[string]string,len(index))
	for id,c:=range index {
		key:=id
		for hop:=0;hop<24;hop++ {
			if root:=strings.ToLower(c.RootID);root!="" && root!=key && index[root].ID!="" {key=root;break}
			parent:=strings.ToLower(c.ParentID)
			if parent=="" || parent==key || parent==id || index[parent].ID=="" {break}
			key,c=parent,index[parent]
		}
		out[id]=key
	}
	return out
}

func recent(c map[string]ledger.Summary,roots map[string]string,includeArchived bool) []string {
	ids:=make([]string,0,len(c))
	for k,v:=range c {if roots[k]==k && (!v.Archived || includeArchived) {ids=append(ids,k)}}
	slices.SortFunc(ids,func(a,b string)int{
		if x:=cmp.Compare(c[b].Modified,c[a].Modified);x!=0 {return x};return cmp.Compare(a,b)
	})
	return ids
}

func (b *Builder) Rebuild(ctx context.Context) (int,error) {
	b.mu.Lock();defer b.mu.Unlock()
	b.local.Invalidate()
	b.ledgerIndex=nil
	local:=b.local.Index(ctx)
	b.rebuild=make(map[string]bool,len(local))
	for k,s:=range local {if !s.Archived && (s.File!="" || s.Transcript!="") {b.rebuild[k]=true}}
	for k,v:=range b.live.summaries {if ledger.SafeID(k) && !rpcSummary(k,jsonx.Obj(v)).Archived {b.rebuild[strings.ToLower(k)]=true}}
	b.rebuildTotal=len(b.rebuild);b.rebuildTime=time.Now().UnixMilli()
	return b.rebuildTotal,ctx.Err()
}

func (b *Builder) rebuildStatus() obj {
	n:=len(b.rebuild)
	return obj{"active":n>0,"completed":b.rebuildTotal-n,"total":b.rebuildTotal,"remaining":n,"updatedAtMs":b.rebuildTime}
}

func (b *Builder) hydrate(ctx context.Context,c ledger.Summary,db ledger.Summary,owner string,force bool) (ledger.Summary,bool,[]string) {
	if c.Archived || ctx.Err()!=nil {return c,false,nil}
	var steps []ledger.Step
	var rejected []ledger.StepSlot
	var collect *[]ledger.StepSlot
	if ledger.NeedsStepRepair(db.Signature) {collect=&rejected}
	next:=c
	if c.File!="" || c.Transcript!="" {
		if !force && c.Signature==db.Signature {return c,false,nil}
		var err error
		next,steps,err=ledger.ReadLocal(ctx,c,0,collect)
		if err!=nil {steps,rejected=nil,nil}
	}
	if len(steps)==0 && len(rejected)==0 && b.live.user!=nil && (c.Running() || db.ID=="" || force || collect!=nil || c.Modified>db.Modified) {
		sig:=ledger.StepSourceVersion+"summary:"+strconv.FormatInt(c.Modified,10)+":"+strconv.Itoa(c.Count)
		if !force && db.Signature==sig {return c,false,nil}
		if out,err:=b.LS.Call(ctx,"GetCascadeTrajectory",obj{"cascadeId":c.ID});err==nil {
			next,steps=ledger.FromRPC(c.ID,out,collect)
			next.Signature=sig
			next.Status,next.NotIdle=c.Status,c.NotIdle
			next=mergeSummary(next,c)
		}
	}
	if len(steps)==0 && len(rejected)==0 {return c,false,nil}
	next.Account=jsonx.First(c.Account,owner)
	if db.ID!="" && owner!="" && db.Account!="" && !strings.EqualFold(db.Account,owner) {
		for i:=range steps {
			if steps[i].Account=="" && steps[i].Created>db.Modified {steps[i].Account=owner}
		}
	}
	if err:=b.store.PutSource(ctx,next,steps,rejected,force);err!=nil {return c,false,nil}
	children:=[]string{}
	for _,s:=range steps {if ids,ok:=s.Detail["subagentCascadeIds"].([]string);ok {children=append(children,ids...)}}
	return next,true,children
}

func (b *Builder) ingest(ctx context.Context,index,db map[string]ledger.Summary,roots map[string]string,active,scope string) {
	ids:=make([]string,0,len(index))
	for k,c:=range index {
		if c.Archived || (c.File=="" && c.Transcript=="" && b.live.user==nil) {continue}
		if b.rebuild[k] || c.Signature!="" && c.Signature!=db[k].Signature || c.Signature=="" &&
			(db[k].ID=="" || c.Modified>db[k].Modified || ledger.NeedsStepRepair(db[k].Signature)) {ids=append(ids,k)}
	}
	score:=func(id string) int {
		if active!="" && roots[id]==active {return 4}
		if index[id].Running() {return 3}
		if b.rebuild[id] {return 2}
		return 1
	}
	slices.SortFunc(ids,func(a,c string)int{
		if n:=cmp.Compare(score(c),score(a));n!=0 {return n}
		if n:=cmp.Compare(index[c].Modified,index[a].Modified);n!=0 {return n}
		return cmp.Compare(a,c)
	})
	budget:=3
	if len(b.rebuild)>0 {budget=8}
	if scope=="capsule" || scope=="conversation" {budget=0;if len(b.rebuild)>0 {budget=2}}
	familyBudget:=24
	for _,id:=range ids {
		if roots[id]!=active || familyBudget<=0 {
			if budget<=0 {break};budget--
		} else {familyBudget--}
		force:=b.rebuild[id]
		c,ok,children:=b.hydrate(ctx,index[id],db[id],b.live.account,force)
		if force && ctx.Err()==nil {delete(b.rebuild,id);b.rebuildTime=time.Now().UnixMilli()}
		if ok {
			index[id]=c
			for _,child:=range children {
				key:=strings.ToLower(child)
				if s:=index[key];s.ID!="" && s.ParentID=="" {s.ParentID=c.ID;index[key]=s}
			}
		}
		if ctx.Err()!=nil {return}
	}
}

func platform() string {if runtime.GOOS=="windows" {return "win32"};return runtime.GOOS}

func (b *Builder) Snapshot(ctx context.Context,opt Options) (obj,error) {
	b.mu.Lock();defer b.mu.Unlock()
	db,rev,err:=b.ledgerSummaries(ctx);if err!=nil {return nil,err}
	now:=time.Now()
	cfg:=b.Settings.Get()
	if opt.Force {b.local.Invalidate()}
	disk:=b.local.Index(ctx)
	b.refreshLive(ctx,opt.Force,len(disk)>0,now)
	index:=combineIndex(disk,db,b.live.summaries)
	roots:=rootMap(index)
	active:=strings.ToLower(opt.Conversation)
	if roots[active]!="" {active=roots[active]}
	if active=="" || index[active].ID=="" {
		for _,id:=range recent(index,roots,false) {if index[id].Running() {active=id;break}}
		if active=="" || index[active].ID=="" {
			if ids:=recent(index,roots,false);len(ids)>0 {active=ids[0]} else {active=""}
		}
	}
	b.ingest(ctx,index,db,roots,active,opt.Scope)
	roots=rootMap(index);if roots[active]!="" {active=roots[active]}
	if opt.Scope!="capsule" && opt.Scope!="conversation" {
		// History revisions also track writes by the optional Node dispatcher.
		_,rev,err=b.ledgerSummaries(ctx);if err!=nil {return nil,err}
	}
	r:=newResolver(b.pricing(),b.configs())
	capsule:=opt.Scope=="capsule"
	historyOnly:=opt.Scope=="consumption" || opt.Scope=="consumption-presets"
	family,activeModel,err:=b.activeConversation(ctx,index,roots,active,r,cfg,(!capsule || opt.Details=="display")&&!historyOnly,opt.Details=="display")
	if err!=nil {return nil,err}
	q:=readQuotas(b.live.quota,b.configs(),r,now.UnixMilli())
	pool:=q.active(activeModel,opt.Pool)
	base:=obj{"timestamp":jsonx.ISO(now),"endpoint":obj{"id":"local","isRemote":false,"label":""},"uiBundleVersion":b.bundleVersion(now)}
	var usage consumptionResult
	if !capsule && opt.Scope!="conversation" {
		usage,err=computeConsumption(ctx,b.store,index,roots,active,b.live.account,opt,q,pool,r,now,rev)
		if err!=nil {return nil,err}
		b.poolUse=make(map[string][2]totals,len(q.pools));b.poolUseAccount=b.live.account
		for k,p:=range q.pools {b.poolUse[k]=[2]totals{p.useHours,p.useWeekly}}
	} else if b.poolUseAccount==b.live.account {
		for k,p:=range q.pools {t:=b.poolUse[k];p.useHours,p.useWeekly=t[0],t[1]}
	}
	if historyOnly {
		base["scope"],base["usageRevision"]=opt.Scope,rev
		if opt.Scope=="consumption-presets" {base["ranges"]=usage.ranges} else {base["consumption"],base["modelBreakdown"]=usage.value,usage.models}
		return base,nil
	}
	quotas:=b.quotaPayload(q,activeModel,cfg,usage.value,now)
	if opt.Scope=="conversation" {
		session,presets,err:=computeSession(ctx,b.store,index,roots,active,b.live.account,opt,q,pool,r,now)
		if err!=nil {return nil,err}
		base["scope"],base["activeCascadeId"],base["account"],base["activeConversation"]="conversation",index[active].ID,b.account(len(recent(index,roots,false))),family
		base["quotas"]=obj{"activePool":quotas["activePool"],"weekly":quotas["weekly"],"weeklyCapacityEstimate":quotas["weeklyCapacityEstimate"]}
		base["consumption"]=obj{"session":session,"sessionPresets":presets}
		updateStepRevision(base,opt)
		return base,nil
	}
	cards,running:=conversationCards(index,roots,active,family)
	account:=b.account(len(cards))
	base["hostPlatform"],base["windowBridge"]=platform(),b.bridgeStatus(cfg)
	base["hostTheme"]=settings.ReadTheme(b.Paths.File(settings.HostTheme))
	base["cloudCodeProxy"]=obj{"state":"disabled","active":false,"ruleCount":0,"appliedModels":[]string{},"upstreamUrl":"","localUrl":"","syncedAtMs":0,"error":""}
	base["cliStatusLine"],base["settings"]=settings.CLIConfig(b.Paths),cfg
	base["contextWindowModels"]=b.contextModels(family)
	cloud:=maps.Clone(r.catalog.Status);if b.cloudError!="" {cloud["lastSyncError"]=b.cloudError}
	fx:=settings.FXStatus(b.Paths.File(settings.FX));if b.fxError!="" {fx["lastError"]=b.fxError}
	base["cloudStatus"],base["fxStatus"],base["account"]=cloud,fx,account
	base["runningConversations"],base["conversations"],base["activeConversation"]=running,cards,family
	base["quotas"],base["cacheRebuild"]=quotas,b.rebuildStatus()
	if capsule {base["scope"]="capsule"} else {base["consumption"],base["modelBreakdown"]=usage.value,usage.models}
	if opt.Conversation=="" || index[active].Running() {b.persistCLI(family,running,quotas,now)}
	updateStepRevision(base,opt)
	return base,nil
}

func (b *Builder) bundleVersion(now time.Time)string {
	if b.bundle=="" || now.Sub(b.bundleAt)>=time.Minute {b.bundle,b.bundleAt=b.Paths.BundleVersion(),now}
	return b.bundle
}

func (b *Builder) bridgeStatus(cfg settings.Values) obj {
	s:=lease.Read(b.Paths.File(lease.File))
	enabled:=cfg["enableWindowOverlay"]!=false
	state:=jsonx.First(s.SyncState,"pending"); if !enabled {state="disabled"}
	return obj{"state":state,"enabled":enabled,"aliveCount":s.AliveCount,"targets":s.Targets,"updatedAtMs":s.Updated,
		"argvUpdatedThisBoot":false,"argvConfigured":s.Targets>0,"launcherConfigured":false,"hasReadOnlyShortcuts":false,
		"stalePortDetected":state=="stale-port","targetProduct":"","macWrapperExists":false,"macDesktopWrapperExists":false,
		"macIdeWrapperExists":false,"macWrapperPaths":[]string{},"canRelaunch":true,"hostI18nAppliedCount":0}
}

func updateStepRevision(v obj,o Options) {
	if o.Details!="display" || !o.HasStepRevision {return}
	a:=jsonx.Obj(v["activeConversation"])
	if a==nil {return}
	agents,_:=a["agents"].([]obj)
	parts:=[]any{a["cascadeId"],jsonx.Obj(v["account"])["email"],a["recentSteps"]}
	for _,agent:=range agents {parts=append(parts,agent["cascadeId"],agent["recentSteps"])}
	b,_:=json.Marshal(parts)
	h:=sha256.Sum256(b)
	rev:=hex.EncodeToString(h[:12])
	v["stepRevision"],v["stepsUnchanged"]=rev,rev==o.StepRevision
	if rev==o.StepRevision {
		delete(a,"recentSteps")
		for _,agent:=range agents {delete(agent,"recentSteps")}
	}
}
