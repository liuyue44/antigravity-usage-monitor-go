// Package proc provides the host process information needed by MCP and LS discovery.
package proc

import (
	"context"
	"os"
	"regexp"
	"strings"
)

type Process struct { PID, Parent int; Command string }

var agy = regexp.MustCompile(`(?i)(?:^|[\s/\\"'])(?:agy|antigravity-cli)(?:\.exe)?(?:["'\s]|$)`)
var hub = regexp.MustCompile(`(?i)(?:^|\s)(?:--hub\b|remote-control\b)`)
var oneShot = regexp.MustCompile(`(?:^|\s)(?:-p\b|--print\b|--print-timeout\b|--output-format\b)`)
var wrapper = regexp.MustCompile(`(?i)(?:^|[\s/\\"'])(?:cmd|powershell|pwsh|sh|bash|zsh|dash|env|node)(?:\.exe)?(?:["'\s]|$)`)

func IsOneShot(cmd string) bool { return agy.MatchString(cmd) && !hub.MatchString(cmd) && oneShot.MatchString(cmd) }

func SkipBridge(ctx context.Context) bool {
	list := Ancestors(ctx)
	if len(list)==0 {return false}
	if IsOneShot(list[0].Command) {return true}
	return len(list)>1 && (list[0].Command=="" || wrapper.MatchString(list[0].Command)) && IsOneShot(list[1].Command)
}

func Ancestors(ctx context.Context) []Process { return ancestors(ctx,os.Getppid()) }

func candidate(name string) bool {
	name=strings.ToLower(name)
	return strings.Contains(name,"language_server") || name=="agy" || name=="agy.exe" || name=="antigravity-cli" || name=="antigravity-cli.exe"
}
