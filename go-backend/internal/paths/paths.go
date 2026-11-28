// Package paths resolves the same plugin and product data roots as the Node panel.
package paths

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

type Paths struct {
	Home, Gemini, Plugin, Panel, Data string
	Products, Daemons []string
}

func Resolve() Paths {
	home, _ := os.UserHomeDir()
	exe, _ := os.Executable()
	cwd, _ := os.Getwd()
	return resolve(home, exe, cwd, os.Getenv)
}

func resolve(home, exe, cwd string, env func(string) string) Paths {
	p := Paths{Home: home, Gemini: strings.TrimSpace(env("ANTIGRAVITY_GEMINI_DIR"))}
	if p.Gemini == "" { p.Gemini = filepath.Join(home, ".gemini") }
	for _, start := range []string{env("USAGE_MONITOR_PLUGIN_ROOT"), filepath.Dir(exe), cwd} {
		if start == "" { continue }
		for d := start; ; d = filepath.Dir(d) {
			if exists(filepath.Join(d, "sidecars", "panel", "index.html")) { p.Plugin = d; break }
			if d == filepath.Dir(d) { break }
		}
		if p.Plugin != "" { break }
	}
	if p.Plugin == "" { p.Plugin = filepath.Join(p.Gemini, "config", "plugins", "usage-monitor") }
	p.Panel = filepath.Join(p.Plugin, "sidecars", "panel")
	custom := strings.TrimSpace(env("USAGE_MONITOR_APP_DATA_DIR"))
	if custom == "" { custom = strings.TrimSpace(env("ANTIGRAVITY_APP_DATA_DIR")) }
	if custom != "" && !strings.ContainsAny(custom, "/\\") && filepath.VolumeName(custom) == "" {
		custom = filepath.Join(p.Gemini, custom)
	}
	desktop, cli, ide := filepath.Join(p.Gemini, "antigravity"), filepath.Join(p.Gemini, "antigravity-cli"), filepath.Join(p.Gemini, "antigravity-ide")
	p.Products = unique([]string{custom, desktop, cli, ide, filepath.Join(p.Gemini, "antigravity-idea")})
	p.Daemons = []string{filepath.Join(cli, "daemon")}
	for _, root := range p.Products { p.Daemons = append(p.Daemons, filepath.Join(root, "daemon")) }
	p.Daemons = unique(p.Daemons)
	if p.Data = strings.TrimSpace(env("USAGE_MONITOR_DATA_DIR")); p.Data != "" { return p }
	if p.Data = env("ANTIGRAVITY_EXECUTABLE_DATA_DIR"); p.Data != "" { return p }
	p.Data = filepath.Join(p.Panel, ".data")
	if strings.TrimSpace(env("ANTIGRAVITY_LS_ADDRESS")) == "test.invalid" { return p }
	pluginData := env("USAGE_MONITOR_PLUGIN_DATA")
	if strings.Contains(pluginData, "$"+"{") { pluginData = "" }
	for _, d := range []string{PanelData(desktop), filepath.Join(desktop,"sidecar_data","usage-monitor","data"), pluginData, PanelData(ide), PanelData(cli)} {
		if exists(d) { p.Data = d; return p }
	}
	switch {
	case exists(desktop): p.Data = PanelData(desktop)
	case pluginData != "": p.Data = pluginData
	case exists(ide): p.Data = PanelData(ide)
	case exists(cli): p.Data = PanelData(cli)
	}
	return p
}

func PanelData(root string) string { return filepath.Join(root, "sidecar_data", "usage-monitor", "panel", "data") }

func (p Paths) File(name string) string { return filepath.Join(p.Data, name) }

func (p Paths) Version() string {
	return manifestVersion(filepath.Join(p.Plugin, "plugin.json"))
}

func exists(p string) bool { if p == "" { return false }; _, err := os.Stat(p); return err == nil }

func unique(list []string) []string {
	seen := make(map[string]bool, len(list))
	out := list[:0]
	for _, s := range list {
		key := filepath.Clean(s)
		if runtime.GOOS == "windows" { key = strings.ToLower(key) }
		if s != "" && !seen[key] { seen[key] = true; out = append(out, s) }
	}
	return out
}
