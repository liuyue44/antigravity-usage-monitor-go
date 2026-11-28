// Package settings owns the shared user preferences and local plugin caches.
package settings

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"usage-monitor/internal/fsatomic"
	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/paths"
)

type Values = jsonx.Object

const (
	File = "settings.json"
	RemotePricing = "remote_pricing_cache.json"
	FX = "fx_rates_cache.json"
	HostTheme = "host-theme-cache.json"
	StatusSnapshot = "cli-status-snapshot.json"
)

var (
	Topbar = strings.Fields("tps ttft context")
	Slots = strings.Fields("context tps ttft avg_tps cost session_cost cache_hit session_tokens quota_auto gemini_5h gemini_weekly argon_weekly claude_5h claude_weekly")
	Presets = map[string][]string{
		"compact": Topbar, "balanced": strings.Fields("tps ttft session_cost quota_auto context"),
		"full": strings.Fields("tps ttft cache_hit session_cost quota_auto context"),
	}
	modules = strings.Fields("metrics context quotas live_tasks")
	metrics = strings.Fields("tps ttft avg_tps step_cost session_cost cache_hit session_tokens context_usage quota_tightest")
	columns = strings.Fields("step time model tps ttft duration tokens_combo tokens_io_cache tokens_custom input_tokens cache_tokens output_tokens cache cost")
)

func Defaults() Values {
	return Values{
		"language": "auto", "displayCurrency": "auto", "themeAccent": "host", "fontScale": "md",
		"modernUi": true, "experimentalModernUi": true, "weeklyTokenBudget": 150000000, "weeklyCostBudget": 100,
		"weeklyLimitMode": "official", "modelDisplayMode": "short", "showUpstreamModel": false,
		"pluginUpdateMode": "manual", "autoUpdatePlugin": false, "windowMountMode": "dual", "vsCodeMountMode": "composer", "enableWindowOverlay": true,
		"popoverWidthMode": "auto", "popoverWidth": 580, "enableCliStatusLine": true, "cliStatusLineSlots": nil,
		"standalonePort": 0, "autoConfigureLaunch": true, "enableRemoteSshTelemetry": true, "topbarMultiSessionMode": "show", "showTopbarMultiSession": true,
		"contextAgentMode": "main", "topbarCapsuleSlots": slices.Clone(Topbar),
		"hoverModules": slices.Clone(modules[:3]), "hoverSyncOverviewMetrics": true, "hoverMetricStyle": "medium",
		"hoverMetricRows": 1, "hoverMetricSizes": Values{}, "hoverMetricTextMode": "title",
		"hoverMetrics": slices.Clone(metrics[:4]), "overviewModules": slices.Clone(modules), "overviewMetricStyle": "medium",
		"overviewMetricRows": 1, "overviewMetricSizes": Values{}, "overviewMetricTextMode": "title",
		"overviewMetrics": slices.Clone(metrics[:4]), "quotaDisplayMode": "used",
		"showStepTurnRail": false, "showStepAgentBadge": true, "showStepSpeedColor": false, "showStepFilterToolbar": false,
		"stepTokenComboFormat": "context:in:cache", "stepTableColumns": strings.Fields("step model tps ttft tokens_combo cache cost"),
		"experimentalQuotaReservation": true, "accountQuotaRefreshMinutes": 60,
		"developerModeEnabled": false, "riskyFeaturesEnabled": false, "accountSwitchRiskAccepted": false,
		"contextWindowRiskAccepted": false, "contextWindowMainEnabled": true, "contextWindowSwarmEnabled": false,
		"modelContextWindows": Values{},
	}
}

func lower(v any) string { return strings.ToLower(strings.TrimSpace(jsonx.Str(v))) }

func choose(v, fallback string, allowed string) string {
	if slices.Contains(strings.Fields(allowed), v) { return v }
	return fallback
}

func Language(v any) string {
	s, _, _ := strings.Cut(strings.ReplaceAll(lower(v), "_", "-"), ".")
	switch {
	case s == "auto" || s == "system": return "auto"
	case s == "zh-hant" || strings.HasPrefix(s,"zh-hant-") || s == "zh-tw" || s == "zh-hk" || s == "zh-mo": return "zh-TW"
	default:
		prefix, _, _ := strings.Cut(s, "-")
		return map[string]string{"zh":"zh-CN", "en":"en-US", "ja":"ja-JP", "ko":"ko-KR","de":"de-DE","fr":"fr-FR","vi":"vi-VN"}[prefix]
	}
}

func list(v any) []string {
	switch a := v.(type) {
	case []string: return a
	case []any:
		out := make([]string, 0, len(a))
		for _, el := range a { out = append(out, jsonx.Str(el)) }
		return out
	}
	return nil
}

func selectList(raw, allowed []string, limit int, alias func(string) string) []string {
	out := make([]string, 0, min(len(raw),limit))
	for _, k := range raw {
		k = strings.TrimSpace(k)
		if alias != nil { k = alias(k) }
		if !slices.Contains(allowed,k) || slices.Contains(out,k) { continue }
		out = append(out,k)
		if len(out) == limit { break }
	}
	return out
}

func CLISlots(v any) []string {
	if p := Presets[lower(v)]; len(p) != 0 { return slices.Clone(p) }
	s := list(v)
	if raw, ok := v.(string); ok {
		s = strings.FieldsFunc(raw, func(r rune) bool { return strings.ContainsRune(" ,|:\t\r\n",r) })
	}
	out := selectList(s,Slots,6,capsuleSlot)
	if len(out) == 0 { return nil }
	return out
}

func EffectiveCLISlots(v Values) []string {
	if s := CLISlots(v["cliStatusLineSlots"]); s != nil { return s }
	if s := CLISlots(v["topbarCapsuleSlots"]); s != nil && !slices.Equal(s,Topbar) { return s }
	return slices.Clone(Presets["balanced"])
}

func capsuleSlot(slot string) string {
	if slot == "step_cost" { return "cost" }
	return slot
}

func off(v any) bool {
	if v == false { return true }
	switch lower(v) { case "false","0","off": return true }
	n, numeric := jsonx.Number(v)
	return numeric && n == 0 && jsonx.Str(v) == ""
}

func multiSessionMode(v, legacy any) string {
	if b, ok := v.(bool); ok { legacy = b }
	switch lower(v) {
	case "running_only", "running", "active_only", "when_running":
		return "running_only"
	case "hide", "hidden", "off", "false":
		return "hide"
	case "show", "always", "on", "true":
		return "show"
	}
	if legacy == false { return "hide" }
	return "show"
}

func quotaRefreshMinutes(v any) int {
	if raw, ok := v.(string); ok {
		switch lower(raw) {
		case "off", "disabled", "none":
			return 0
		}
		v = strings.TrimSpace(raw)
	}
	if n, ok := jsonx.Number(v); ok && slices.Contains([]float64{0,10,30,60,180,360,720,1440}, n) {
		return int(n)
	}
	return 60
}

var modelID = regexp.MustCompile("^(MODEL_[A-Z0-9_]{1,120}|model:[a-z0-9][a-z0-9._-]{0,119})$")
var windowControl = regexp.MustCompile(`[\x00-\x1f\x7f]`)

func Normalize(in Values) Values {
	out := Defaults()
	if lang := Language(in["language"]); lang != "" { out["language"] = lang }
	currency := strings.ToUpper(strings.TrimSpace(jsonx.Str(in["displayCurrency"])))
	out["displayCurrency"] = choose(currency,"auto","USD CNY JPY KRW TWD HKD EUR GBP AUD CAD CHF SGD INR BRL MXN THB VND IDR MYR PHP")
	out["themeAccent"] = choose(lower(in["themeAccent"]),"host","host blue emerald amber violet cyan rose")
	out["fontScale"] = choose(lower(in["fontScale"]),"md","sm md lg xl")
	out["modernUi"] = !off(in["modernUi"])
	out["experimentalModernUi"] = out["modernUi"]
	for _, key := range []string{"enableCliStatusLine","hoverSyncOverviewMetrics","showStepAgentBadge","contextWindowMainEnabled"} { out[key] = in[key] != false }
	multi := multiSessionMode(in["topbarMultiSessionMode"], in["showTopbarMultiSession"])
	out["topbarMultiSessionMode"], out["showTopbarMultiSession"] = multi, multi != "hide"
	for _, key := range []string{"autoConfigureLaunch","enableRemoteSshTelemetry","experimentalQuotaReservation"} { out[key] = !off(in[key]) }
	for _, key := range []string{"developerModeEnabled","showStepTurnRail","showStepSpeedColor","showStepFilterToolbar"} { out[key] = in[key] == true }
	risky := out["developerModeEnabled"] == true && in["riskyFeaturesEnabled"] == true
	out["riskyFeaturesEnabled"] = risky
	for _, key := range []string{"accountSwitchRiskAccepted","contextWindowRiskAccepted","contextWindowSwarmEnabled"} { out[key] = risky && in[key] == true }
	out["weeklyCostBudget"] = positive(in["weeklyCostBudget"], 100)
	tokenBudget := in["weeklyTokenBudget"]
	if tokenBudget == nil { tokenBudget = in["weeklyTokenLimit"] }
	out["weeklyTokenBudget"] = positive(tokenBudget, 150000000)
	switch lower(in["weeklyLimitMode"]) {
	case "custom_tokens","tokens": out["weeklyLimitMode"] = "custom_tokens"
	case "custom_cost","cost": out["weeklyLimitMode"] = "custom_cost"
	}
	mode := lower(in["modelDisplayMode"])
	switch mode {
	case "upstream","raw","full": mode = "upstream"
	case "upstream_compact","compact_upstream","trimmed": mode = "upstream_compact"
	case "short":
	default: mode = "short"; if in["showUpstreamModel"] == true { mode = "upstream" }
	}
	out["modelDisplayMode"],out["showUpstreamModel"] = mode,mode != "short"
	fallback := "manual"; if in["autoUpdatePlugin"] == true { fallback = "auto" }
	mode = choose(lower(in["pluginUpdateMode"]),fallback,"off manual auto")
	out["pluginUpdateMode"],out["autoUpdatePlugin"] = mode,mode == "auto"
	mode = lower(in["windowMountMode"])
	switch mode {
	case "composer","input": mode = "composer"
	case "sidebar","sidebar_only","off": mode = "sidebar"
	case "dual","topbar": mode = "dual"
	default: mode = "dual"; if in["enableWindowOverlay"] == false { mode = "sidebar" }
	}
	out["windowMountMode"],out["enableWindowOverlay"] = mode,mode != "sidebar"
	if m := lower(in["vsCodeMountMode"]); m == "dual" || m == "topbar" { out["vsCodeMountMode"] = "dual" }
	switch lower(in["popoverWidthMode"]) { case "custom", "fixed": out["popoverWidthMode"] = "custom" }
	if n, ok := jsonx.Number(in["popoverWidth"]); ok && n > 0 { out["popoverWidth"] = int(min(1080,max(440,n+0.5))) }
	if n := jsonx.Num(in["standalonePort"]); n >= 1024 && n <= 65535 && n == float64(int(n)) { out["standalonePort"] = int(n) }
	out["accountQuotaRefreshMinutes"] = quotaRefreshMinutes(in["accountQuotaRefreshMinutes"])
	out["contextAgentMode"] = choose(lower(in["contextAgentMode"]),"main","main auto")
	out["quotaDisplayMode"] = choose(lower(in["quotaDisplayMode"]),"used","used remaining")
	if s := CLISlots(in["cliStatusLineSlots"]); s != nil { out["cliStatusLineSlots"] = s }
	if s := list(in["topbarCapsuleSlots"]); s != nil {
		p := selectList(s,Slots,5,capsuleSlot)
		if len(p)==0 { p=[]string{"context"} }
		out["topbarCapsuleSlots"] = p
	}
	if s := list(in["hoverModules"]); s != nil { out["hoverModules"] = selectList(s,modules,4,nil) }
	if s := list(in["overviewModules"]); s != nil {
		p := selectList(s,modules,4,nil); if len(p) == 0 { p = []string{"metrics"} }; out["overviewModules"] = p
	}
	for _, section := range []string{"hover", "overview"} {
		normalizeMetricLayout(in, out, section)
	}
	if s := list(in["stepTableColumns"]); s != nil {
		p := selectList(s,columns,len(columns),nil)
		for _, k := range []string{"step","model","tps"} {
			if len(p) >= 2 { break }; if !slices.Contains(p,k) { p = append(p,k) }
		}
		out["stepTableColumns"] = p
	}
	if v := tokenCombo(jsonx.Str(in["stepTokenComboFormat"])); v != "" { out["stepTokenComboFormat"] = v }
	windows := out["modelContextWindows"].(Values)
	for k,v := range jsonx.Obj(in["modelContextWindows"]) {
		if modelID.MatchString(k) && k!="MODEL_UNSPECIFIED" && k!="MODEL_UNKNOWN" && validWindowOption(v) { windows[k] = v }
	}
	return out
}

func positive(v any, fallback float64) float64 {
	if n := jsonx.Num(v); n > 0 { return n }; return fallback
}

func validWindowOption(v any) bool {
	s:=jsonx.Str(v)
	return len(s)>0 && len(s)<=80 && strings.TrimSpace(s)==s && !strings.EqualFold(s,"default") && !windowControl.MatchString(s)
}

func tokenCombo(raw string) string {
	var out []string
	for _, x := range strings.FieldsFunc(strings.ToLower(raw),func(r rune) bool { return strings.ContainsRune(":/,|",r) }) {
		x = strings.TrimSpace(x)
		switch x {
		case "ctx","上下文": x = "context"
		case "input","new","输入","新输入": x = "in"
		case "cached","cache_read","cacheread","缓存","缓存读": x = "cache"
		case "output","输出","总输出": x = "out"
		case "thinking","思考": x = "think"
		case "body","resp","response","text","正文","回复": x = "reply"
		case "all","sum","总计","总token": x = "total"
		}
		if choose(x,"","context in cache out think reply total") != "" && !slices.Contains(out,x) {
			out = append(out,x)
			if len(out)==4 { break }
		}
	}
	return strings.Join(out,":")
}

type Store struct {
	Paths paths.Paths
	mu sync.Mutex
	value Values
	mod time.Time
	size int64
}

// Get returns a read-only snapshot; Update always rereads the lossless file.
func (s *Store) Get() Values {
	s.mu.Lock(); defer s.mu.Unlock()
	path := s.Paths.File(File)
	st, err := os.Stat(path)
	if err != nil {
		if s.value == nil || !s.mod.IsZero() { s.value, s.mod = Defaults(), time.Time{} }
	} else if s.value == nil || !st.ModTime().Equal(s.mod) || st.Size() != s.size {
		var raw Values
		if fsatomic.ReadJSON(path,&raw) == nil || s.value == nil { s.value = Normalize(raw) }
		s.mod, s.size = st.ModTime(), st.Size()
	}
	return s.value
}

func (s *Store) Invalidate() { s.mu.Lock(); s.value = nil; s.mu.Unlock() }

func (s *Store) Update(patch Values, reset bool) (Values,error) {
	s.mu.Lock(); defer s.mu.Unlock()
	raw := make(map[string]json.RawMessage)
	path := s.Paths.File(File)
	if err := fsatomic.ReadJSON(path,&raw); err != nil && !errors.Is(err,fs.ErrNotExist) { return nil,err }
	if raw == nil { raw = make(map[string]json.RawMessage) }
	var current Values
	b,_ := json.Marshal(raw)
	_ = json.Unmarshal(b,&current)
	if current == nil { current = Values{} }
	if reset {
		current = Defaults()
	} else {
		current = Normalize(current)
		previousHoverStyle, previousOverviewStyle := current["hoverMetricStyle"], current["overviewMetricStyle"]
		for k,v := range patch {
			if strings.HasPrefix(k,"__") || k=="endpointId" || k=="modelContextWindows" {continue}
			if k=="weeklyCostBudget" || k=="weeklyTokenBudget" || k=="weeklyTokenLimit" {
				if jsonx.Num(v)<=0 {continue}
			}
			current[k]=v
		}
		if v,ok:=patch["experimentalModernUi"];ok {if _,newer:=patch["modernUi"];!newer {current["modernUi"]=v}}
		if mode, explicit := patch["topbarMultiSessionMode"]; explicit {
			current["topbarMultiSessionMode"] = multiSessionMode(mode, patch["showTopbarMultiSession"])
		} else if show, ok := patch["showTopbarMultiSession"].(bool); ok {
			current["topbarMultiSessionMode"] = multiSessionMode(nil, show)
		}
		for _, section := range []string{"hover", "overview"} {
			style, rows, sizes := section+"MetricStyle", section+"MetricRows", section+"MetricSizes"
			if next, hasStyle := patch[style]; hasStyle {
				_, hasRows := patch[rows]
				_, hasSizes := patch[sizes]
				_, hasMetrics := patch[section+"Metrics"]
				previous := previousOverviewStyle
				if section == "hover" { previous = previousHoverStyle }
				if !hasRows && !hasSizes && (!hasMetrics || metricStyle(next) != previous) {
					delete(current, rows)
					delete(current, sizes)
				}
			}
		}
		for _, pair := range [][2]string{{"showUpstreamModel","modelDisplayMode"},{"autoUpdatePlugin","pluginUpdateMode"},{"enableWindowOverlay","windowMountMode"},{"weeklyTokenLimit","weeklyTokenBudget"}} {
			if v, ok := patch[pair[0]]; ok {
				if _, newer := patch[pair[1]]; !newer {
					if pair[0]=="weeklyTokenLimit" && jsonx.Num(v)<=0 {continue}
					if pair[0]=="enableWindowOverlay" && v==true && current[pair[1]]=="composer" {continue}
					delete(current,pair[1])
				}
			}
		}
	}
	value := Normalize(current)
	if reset { value = Defaults(); delete(raw,"weeklyTokenLimit"); delete(raw,"hoverLargeMetrics") }
	for k,v := range value { raw[k],_ = json.Marshal(v) }
	if !reset {
		for k,v := range patch {
			if _, known := value[k]; !known && k != "endpointId" && !strings.HasPrefix(k,"__") { raw[k],_ = json.Marshal(v) }
		}
	}
	if err := fsatomic.WriteJSONIfChanged(path,raw); err != nil { return nil,err }
	s.value = nil
	return maps.Clone(value),nil
}
