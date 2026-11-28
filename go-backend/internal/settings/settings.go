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
		"pluginUpdateMode": "manual", "autoUpdatePlugin": false, "windowMountMode": "dual", "enableWindowOverlay": true,
		"popoverWidthMode": "auto", "popoverWidth": 580, "enableCliStatusLine": true, "cliStatusLineSlots": nil,
		"standalonePort": 0, "autoConfigureLaunch": true, "enableRemoteSshTelemetry": true, "showTopbarMultiSession": true,
		"contextAgentMode": "main", "topbarCapsuleSlots": slices.Clone(Topbar),
		"hoverModules": slices.Clone(modules[:3]), "hoverSyncOverviewMetrics": true, "hoverMetricStyle": "medium",
		"hoverMetrics": slices.Clone(metrics[:4]), "overviewModules": slices.Clone(modules), "overviewMetricStyle": "medium",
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
	switch s := strings.ReplaceAll(lower(v), "_", "-"); {
	case s == "auto" || s == "system": return "auto"
	case strings.HasPrefix(s,"zh-hant") || s == "zh-tw" || s == "zh-hk" || s == "zh-mo": return "zh-TW"
	default:
		prefix, _, _ := strings.Cut(s, "-")
		return map[string]string{"zh":"zh-CN", "en":"en-US", "ja":"ja-JP", "ko":"ko-KR","de":"de-DE","fr":"fr-FR"}[prefix]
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
	out := selectList(s,Slots,6,strings.ToLower)
	if len(out) == 0 { return nil }
	return out
}

func EffectiveCLISlots(v Values) []string {
	if s := CLISlots(v["cliStatusLineSlots"]); s != nil { return s }
	return slices.Clone(Presets["balanced"])
}

func off(v any) bool {
	if v == false { return true }
	switch lower(v) { case "false","0","off": return true }
	n, numeric := jsonx.Number(v)
	return numeric && n == 0 && jsonx.Str(v) == ""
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
	for _, key := range []string{"enableCliStatusLine","showTopbarMultiSession","hoverSyncOverviewMetrics","showStepAgentBadge","contextWindowMainEnabled"} { out[key] = in[key] != false }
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
	out["popoverWidthMode"] = choose(lower(in["popoverWidthMode"]),"auto","auto custom")
	if n, ok := jsonx.Number(in["popoverWidth"]); ok && n > 0 { out["popoverWidth"] = min(1080,max(440,int(n+0.5))) }
	if n := jsonx.Num(in["standalonePort"]); n >= 1024 && n <= 65535 && n == float64(int(n)) { out["standalonePort"] = int(n) }
	if n := jsonx.Num(in["accountQuotaRefreshMinutes"]); slices.Contains([]float64{10,30,60,180,360,720,1440},n) { out["accountQuotaRefreshMinutes"] = int(n) }
	out["contextAgentMode"] = choose(jsonx.Str(in["contextAgentMode"]),"main","main auto")
	out["quotaDisplayMode"] = choose(lower(in["quotaDisplayMode"]),"used","used remaining")
	for _, k := range []string{"hoverMetricStyle","overviewMetricStyle"} { out[k] = choose(lower(in[k]),"medium","medium large") }
	if s := CLISlots(in["cliStatusLineSlots"]); s != nil { out["cliStatusLineSlots"] = s }
	if s := selectList(list(in["topbarCapsuleSlots"]),Slots,5,nil); len(s) != 0 { out["topbarCapsuleSlots"] = s }
	if s := list(in["hoverModules"]); s != nil { out["hoverModules"] = selectList(s,modules,4,nil) }
	if s := list(in["overviewModules"]); s != nil {
		p := selectList(s,modules,4,nil); if len(p) == 0 { p = []string{"metrics"} }; out["overviewModules"] = p
	}
	for _, k := range []string{"hoverMetrics","overviewMetrics"} {
		s := list(in[k])
		if k == "hoverMetrics" && s == nil { if legacy := list(in["hoverLargeMetrics"]); legacy != nil { s = append(slices.Clone(legacy),metrics[:4]...) } }
		if s != nil {
			p := selectList(s,metrics,4,func(k string) string { if k == "cost" { return "step_cost" }; return k })
			if len(p) == 0 { p = []string{"tps"} }
			out[k] = p
		}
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
		if choose(x,"","context in cache out think reply total") != "" && !slices.Contains(out,x) { out = append(out,x) }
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
		for k,v := range patch {
			if strings.HasPrefix(k,"__") || k=="endpointId" || k=="modelContextWindows" {continue}
			if k=="weeklyCostBudget" || k=="weeklyTokenBudget" || k=="weeklyTokenLimit" {
				if jsonx.Num(v)<=0 {continue}
			}
			current[k]=v
		}
		if v,ok:=patch["experimentalModernUi"];ok {if _,newer:=patch["modernUi"];!newer {current["modernUi"]=v}}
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
