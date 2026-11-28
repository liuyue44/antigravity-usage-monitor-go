package ledger

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func workspacePath(s string) string {
	s=strings.TrimSpace(s)
	if s=="" {return ""}
	if u,err:=url.Parse(s);err==nil && u.Scheme=="file" {
		s=u.Path
		if len(s)>2 && s[0]=='/' && s[2]==':' {s=s[1:]}
		if u.Host!="" {s="//"+u.Host+s}
	}
	s=strings.TrimRight(strings.ReplaceAll(s,"\\","/"),"/")
	if runtime.GOOS=="windows" {s=strings.ToLower(s)}
	return s
}

func WorkspaceConversation(ctx context.Context, root, cwd string) string {
	needle:=workspacePath(cwd)
	if needle=="" {return ""}
	file:=filepath.Join(root,"conversation_summaries.db")
	if _,err:=os.Stat(file);err!=nil {return ""}
	db,err:=openReadOnly(file);if err!=nil {return ""};defer db.Close()
	rows,err:=db.QueryContext(ctx,"SELECT conversation_id,workspace FROM conversations_fts WHERE chunk_index=-1 ORDER BY last_modified_time DESC LIMIT 40")
	if err!=nil {return ""};defer rows.Close()
	for rows.Next(){
		var id,path string
		if rows.Scan(&id,&path)==nil && SafeID(id) && workspacePath(path)==needle {return id}
	}
	return ""
}
