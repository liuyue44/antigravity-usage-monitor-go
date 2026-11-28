package telemetry

import (
	"cmp"
	"context"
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
	endpointID, endpointLabel string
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
	poolUse poolUsage
	poolUseAccount string
	poolUseWindows [32]byte
	poolWeek obj
	usageCache recentCache[usageKey,usageSnapshot]
	familyCache recentCache[familyKey,familySnapshot]
	sessionCache recentCache[usageKey,sessionSnapshot]
	observedSources map[string]sourceObservation
	quotaHelper quotaHelper
}

type sourceObservation struct {
	stamp, account string
	seq int64
	covered bool
}

func New(p paths.Paths,s *settings.Store,c *ls.Client) *Builder {
	return &Builder{Paths:p,Settings:s,LS:c,local:ledger.Local{Roots:p.Products}}
}

func NewRemote(p paths.Paths,s *settings.Store,c *ls.Client,id,label string) *Builder {
	return &Builder{Paths:p,Settings:s,LS:c,endpointID:id,endpointLabel:label}
}

func (b *Builder) Close() error {
	b.mu.Lock();defer b.mu.Unlock()
	if b.quotaHelper.cancel!=nil {b.quotaHelper.cancel()}
	if b.store==nil {return nil}
	err:=b.store.Close();b.store=nil
	b.ledgerIndex=nil
	b.resetCaches()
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
	b.poolUse,b.poolWeek=nil,nil
	b.observedSources=nil
	b.resetCaches()
}

func (b *Builder) SyncResult(source string,err error) {
	b.mu.Lock();defer b.mu.Unlock()
	var message string;if err!=nil {message=err.Error()}
	if source=="cloud" {b.cloudError=message;b.catalog=nil;b.resetCaches()} else {b.fxError=message}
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
	if w:=jsonx.Arr(v["workspaces"]);workspace=="" && len(w)>0 {
		first:=jsonx.Obj(w[0])
		workspace=jsonx.First(first["workspaceFolderAbsoluteUri"],first["gitRootAbsoluteUri"])
	}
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
		file:="trajectory_store.sqlite"
		if b.endpointID!="" {file="trajectory_store_"+b.endpointID+".sqlite"}
		b.store,err=ledger.Open(ctx,b.Paths.File(file))
		if err!=nil {return nil,0,err}
	}
	seq:=b.store.Revision(ctx)
	if b.ledgerIndex==nil || b.indexRevision!=seq {
		s,err:=b.store.Summaries(ctx);if err!=nil {return nil,0,err}
		b.ledgerIndex=make(map[string]ledger.Summary,len(s))
		for _,c:=range s {b.ledgerIndex[strings.ToLower(c.ID)]=c}
		b.indexRevision=seq
		b.resetCaches()
	}
	return b.ledgerIndex,seq,nil
}

func combineIndex(disk,db map[string]ledger.Summary,remote obj) map[string]ledger.Summary {
	index:=make(map[string]ledger.Summary,len(disk)+len(db))
	for id,c:=range db {
		// A persisted "running" state does not imply a running host after restart.
		c.NotIdle,c.Status,c.BackgroundTaskOnly=false,"",false
		index[id]=c
	}
	for id,s:=range disk {
		old:=db[id]
		if s.Running() {
			s.TaskSteps,s.ActivityStarted,s.ActivityTool,s.ActivityDetail=old.TaskSteps,old.ActivityStarted,old.ActivityTool,old.ActivityDetail
			s.BackgroundTaskOnly=old.BackgroundTaskOnly && s.Status!="CASCADE_RUN_STATUS_RUNNING"
		}
		index[id]=mergeSummary(s,index[id])
	}
	for id,v:=range remote {
		if !ledger.SafeID(id) {continue}; key:=strings.ToLower(id)
		old:=index[key];c:=rpcSummary(id,jsonx.Obj(v))
		if old.File!="" || old.Transcript!="" {
			c.File,c.Transcript,c.Signature,c.Source,c.FileModified=old.File,old.Transcript,old.Signature,old.Source,old.FileModified
		}
		if c.Modified>=old.Modified || c.Running() || old.ID=="" {
			if c.Running() || old.BackgroundTaskOnly {
				c.TaskSteps,c.ActivityStarted,c.ActivityTool,c.ActivityDetail=old.TaskSteps,old.ActivityStarted,old.ActivityTool,old.ActivityDetail
				c.BackgroundTaskOnly=old.BackgroundTaskOnly && c.Status!="CASCADE_RUN_STATUS_RUNNING"
				c.NotIdle=c.NotIdle || c.BackgroundTaskOnly
			}
			index[key]=mergeSummary(c,old)
		}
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

func rpcSourceStamp(c ledger.Summary) string {
	return ledger.StepSourceVersion+"summary:"+strconv.FormatInt(c.Modified,10)+":"+strconv.Itoa(c.Count)
}

func observeSource(c ledger.Summary, db ledger.Summary, owner string, covered bool) sourceObservation {
	return sourceObservation{c.Signature+"|"+rpcSourceStamp(c),owner,db.Seq,covered}
}

func (b *Builder) rememberSource(c ledger.Summary, db ledger.Summary, owner string, covered bool) {
	if len(b.observedSources)>=512 {clear(b.observedSources)}
	if b.observedSources==nil {b.observedSources=make(map[string]sourceObservation)}
	b.observedSources[strings.ToLower(c.ID)]=observeSource(c,db,owner,covered)
}

func (b *Builder) hydrate(ctx context.Context,c ledger.Summary,db ledger.Summary,owner string,force bool) (ledger.Summary,bool,[]string) {
	if c.Archived || ctx.Err()!=nil {return c,false,nil}
	var steps []ledger.Step
	var rejected []ledger.StepSlot
	var collect *[]ledger.StepSlot
	if ledger.NeedsStepRepair(db.Signature) {collect=&rejected}
	next:=c
	readOK:=false
	if c.File!="" || c.Transcript!="" {
		if !force && c.Signature==db.Signature {return c,false,nil}
		source:=c
		source.TaskSteps,source.BackgroundTaskOnly,source.ActivityStarted,source.ActivityTool,source.ActivityDetail=nil,false,0,"",""
		var err error
		next,steps,err=ledger.ReadLocal(ctx,source,0,collect)
		readOK=err==nil
		if err!=nil {steps,rejected=nil,nil}
	}
	if len(steps)==0 && len(rejected)==0 && next.TaskSteps==nil && !next.BackgroundTaskOnly && b.live.user!=nil &&
		(c.Running() || db.ID=="" || force || collect!=nil || c.Modified>db.Modified) {
		sig:=rpcSourceStamp(c)
		if !force && db.Signature==sig {
			b.rememberSource(c,db,owner,false)
			return c,false,nil
		}
		if out,err:=b.LS.Call(ctx,"GetCascadeTrajectory",obj{"cascadeId":c.ID});err==nil {
			readOK=true
			next,steps=ledger.FromRPC(c.ID,out,collect)
			next.Signature=sig
			next.Status,next.NotIdle=c.Status,c.NotIdle
			next=mergeSummary(next,c)
		}
	}
	if len(steps)==0 && len(rejected)==0 && !(readOK && (next.TaskSteps!=nil || next.BackgroundTaskOnly || db.TaskSteps!=nil || db.BackgroundTaskOnly)) {
		if readOK && ctx.Err()==nil {b.rememberSource(c,db,owner,false)}
		return c,false,nil
	}
	next.Account=jsonx.First(c.Account,owner)
	if db.ID!="" && owner!="" && db.Account!="" && !strings.EqualFold(db.Account,owner) {
		for i:=range steps {
			if steps[i].Account=="" && steps[i].Created>db.Modified {steps[i].Account=owner}
		}
	}
	dbAfter:=next
	changed,err:=b.store.PutSource(ctx,&dbAfter,steps,rejected,force)
	if err!=nil {return c,false,nil}
	if !changed {
		b.rememberSource(c,db,owner,false)
		return c,false,nil
	}
	b.rememberSource(c,dbAfter,owner,false)
	children:=[]string{}
	for _,s:=range steps {if ids,ok:=s.Detail["subagentCascadeIds"].([]string);ok {children=append(children,ids...)}}
	return next,true,children
}

func (b *Builder) ingest(ctx context.Context,index,db map[string]ledger.Summary,roots map[string]string,active,scope string,force bool) bool {
	ids:=make([]string,0,len(index))
	for k,c:=range index {
		if c.Archived || (c.File=="" && c.Transcript=="" && b.live.user==nil) {continue}
		old,rebuilding:=db[k],b.rebuild[k]
		if rebuilding || c.Signature!="" && c.Signature!=old.Signature || c.Signature=="" &&
			(old.ID=="" || c.Modified>old.Modified || ledger.NeedsStepRepair(old.Signature)) {
			if !force && !rebuilding {
				// A coverage-only memo must stop matching when the session becomes active.
				covered:=c.File!="" && k!=active && !c.Running() && old.ID!="" && old.Signature=="" && old.Count>0 &&
					max(c.Modified,c.FileModified)<=old.Modified+2000
				if seen,ok:=b.observedSources[k];ok && seen==observeSource(c,old,b.live.account,covered) {continue}
				if covered {
					b.rememberSource(c,old,b.live.account,true)
					continue
				}
			}
			ids=append(ids,k)
		}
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
	if scope=="capsule" || scope=="conversation" {budget=2}
	familyBudget:=24
	wrote:=false
	for _,id:=range ids {
		if roots[id]!=active || familyBudget<=0 {
			if (scope=="capsule" || scope=="conversation") && len(b.rebuild)==0 && !index[id].Running() {continue}
			if budget<=0 {break};budget--
		} else {familyBudget--}
		force:=b.rebuild[id]
		c,ok,children:=b.hydrate(ctx,index[id],db[id],b.live.account,force)
		if force && ctx.Err()==nil {delete(b.rebuild,id);b.rebuildTime=time.Now().UnixMilli()}
		if ok {
			wrote=true
			index[id]=c
			for _,child:=range children {
				key:=strings.ToLower(child)
				if s:=index[key];s.ID!="" && s.ParentID=="" {s.ParentID=c.ID;index[key]=s}
			}
		}
		if ctx.Err()!=nil {break}
	}
	return wrote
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
	if b.ingest(ctx,index,db,roots,active,opt.Scope,opt.Force) {
		roots=rootMap(index);if roots[active]!="" {active=roots[active]}
		// Every scope must observe writes made by this poll before using its caches.
		_,rev,err=b.ledgerSummaries(ctx);if err!=nil {return nil,err}
	}
	configs:=b.configs()
	r:=newResolver(b.pricing(),configs)
	models:=modelStamp(r)
	accountKey:=strings.ToLower(b.live.account)
	capsule:=opt.Scope=="capsule"
	historyOnly:=opt.Scope=="consumption" || opt.Scope=="consumption-presets"
	family,err:=b.cachedConversation(ctx,familyKey{rev:rev,active:active,account:accountKey,catalog:b.catalogSig,models:models,
		includeSteps:(!capsule || opt.Details=="display")&&!historyOnly,display:opt.Details=="display"},index,roots,r,cfg)
	if err!=nil {return nil,err}
	activeModel:=family.model
	q:=readQuotas(b.live.quota,configs,r,now.UnixMilli())
	pool:=q.active(activeModel,opt.Pool)
	quota:=quotaStamp(q,now.UnixMilli())
	endpoint:=obj{"id":jsonx.First(b.endpointID,"local"),"isRemote":b.endpointID!="","label":b.endpointLabel}
	base:=obj{"timestamp":jsonx.ISO(now),"endpoint":endpoint,"uiBundleVersion":b.bundleVersion(now),"accountingRev":rev}
	key:=usageKey{rev:rev,minute:now.Unix()/60,start:opt.Start,end:opt.End,account:accountKey,active:active,
		rangeKey:opt.Range,catalog:b.catalogSig,models:models,quota:quota,presets:opt.Scope=="consumption-presets"}
	if pool!=nil {key.pool=pool.key}
	var usage consumptionResult
	if !capsule {key.history=historyStamp(index,roots)}
	if !capsule && opt.Scope!="conversation" {
		usage,err=b.cachedConsumption(ctx,key,index,roots,opt,q,pool,r,now)
		if err!=nil {return nil,err}
	} else if b.poolUseAccount==accountKey && b.poolUseWindows==quota {
		b.poolUse.restore(q)
	}
	if historyOnly {
		base["scope"],base["usageRevision"]=opt.Scope,rev
		if opt.Scope=="consumption-presets" {base["ranges"]=usage.ranges} else {base["consumption"],base["modelBreakdown"]=usage.value,usage.models}
		return base,nil
	}
	quotas:=b.quotaPayload(q,activeModel,cfg,usage.value,index,now)
	if opt.Scope=="conversation" {
		session,presets,err:=b.cachedSession(ctx,key,index,roots,opt,q,pool,r,now)
		if err!=nil {return nil,err}
		base["scope"],base["activeCascadeId"],base["account"]="conversation",index[active].ID,b.account(len(recent(index,roots,false)))
		base["quotas"]=obj{"activePool":quotas["activePool"],"weekly":quotas["weekly"],"weeklyCapacityEstimate":quotas["weeklyCapacityEstimate"]}
		base["consumption"]=obj{"session":session,"sessionPresets":presets}
		family.copyTo(base,opt)
		return base,nil
	}
	cards,running:=conversationCards(index,roots,active,family.value)
	account:=b.account(len(cards))
	base["hostPlatform"],base["windowBridge"]=platform(),b.bridgeStatus(cfg)
	base["hostTheme"]=settings.ReadTheme(b.Paths.File(settings.HostTheme))
	base["cloudCodeProxy"]=obj{"state":"disabled","active":false,"ruleCount":0,"appliedModels":[]string{},"upstreamUrl":"","localUrl":"","syncedAtMs":0,"error":""}
	base["cliStatusLine"],base["settings"]=settings.CLIConfig(b.Paths),cfg
	base["contextWindowModels"]=b.contextModels(family.value)
	cloud:=maps.Clone(r.catalog.Status);if b.cloudError!="" {cloud["lastSyncError"]=b.cloudError}
	fx:=settings.FXStatus(b.Paths.File(settings.FX));if b.fxError!="" {fx["lastError"]=b.fxError}
	base["cloudStatus"],base["fxStatus"],base["account"]=cloud,fx,account
	base["runningConversations"],base["conversations"]=running,cards
	base["quotas"],base["cacheRebuild"]=quotas,b.rebuildStatus()
	if safety:=b.quotaHelper.safety;safety!=nil {base["safetyMonitor"]=cloneObject(safety)}
	if capsule {base["scope"]="capsule"} else {base["consumption"],base["modelBreakdown"]=usage.value,usage.models}
	if b.endpointID=="" && (opt.Conversation=="" || index[active].Running()) {b.persistCLI(family.value,running,quotas,now)}
	family.copyTo(base,opt)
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
		"macIdeWrapperExists":false,"macWrapperPaths":[]string{},"canRelaunch":true,"hostI18nAppliedCount":s.HostI18nAppliedCount}
}

