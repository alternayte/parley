package export

import (
	"bytes"
	"html/template"
	"time"

	"github.com/alternayte/parley/internal/render"
)

// page is a self-contained HTML transcript: no script, no remote content. html/template escapes every value.
var page = template.Must(template.New("transcript").Funcs(template.FuncMap{
	"when": func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05 UTC") },
	"who": func(m *render.Message) string {
		if m.User == nil {
			return "System"
		}
		return m.User.Name()
	},
	"text": func(m *render.Message) string {
		switch {
		case m.Erased:
			return "The content of this message is erased."
		case m.Type == "deleted":
			return "This message was deleted."
		case m.Text == nil:
			return ""
		}
		return *m.Text
	},
}).Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'">
<title>Transcript of {{.Channel.CID}}</title>
<style>
body { font: 15px/1.5 system-ui, sans-serif; color: #1c232b; max-width: 46rem; margin: 2rem auto; padding: 0 1rem; }
h1 { font-size: 1.25rem; margin: 0 0 .25rem; }
.meta { color: #5b6672; font-size: .85rem; margin-bottom: 1.5rem; }
.msg { border-top: 1px solid #dde2e7; padding: .6rem 0; }
.who { font-weight: 600; }
.when { color: #5b6672; font-size: .8rem; margin-left: .5rem; }
.text { white-space: pre-wrap; margin-top: .2rem; }
.note { color: #5b6672; font-style: italic; }
.reply { margin-left: 1.5rem; border-left: 2px solid #dde2e7; padding-left: .75rem; }
.files, .revs { color: #5b6672; font-size: .85rem; }
</style>
</head>
<body>
<h1>{{if .Channel.Name}}{{.Channel.Name}}{{else}}{{.Channel.CID}}{{end}}</h1>
<p class="meta">Channel {{.Channel.CID}}. {{if .Full}}Full view.{{else}}The view of one member.{{end}} Made {{when .Made}}.</p>
{{range .Lines}}{{if eq .Type "seq.skip"}}<div class="msg note">A message that this view may not see (seq {{.Seq}}).</div>
{{else if .Message}}<div class="msg"><span class="who">{{who .Message}}</span><span class="when">{{when .Message.CreatedAt}}</span>
<div class="text{{if or .Message.Erased (eq .Message.Type "deleted")}} note{{end}}">{{text .Message}}</div>
{{if .Message.Attachments}}<div class="files">Files: {{range $i, $a := .Message.Attachments}}{{if $i}}, {{end}}{{if $a.Name}}{{$a.Name}}{{else}}{{$a.URL}}{{end}}{{end}}</div>{{end}}
{{if .Revisions}}<div class="revs">Revisions: {{range .Revisions}}<div>{{.Revision}}: {{.Text}}</div>{{end}}</div>{{end}}
{{range .Replies}}<div class="reply"><span class="who">{{who .}}</span><span class="when">{{when .CreatedAt}}</span><div class="text">{{text .}}</div></div>{{end}}
</div>
{{end}}{{end}}
</body>
</html>
`))

func transcriptHTML(lines []line, full bool) ([]byte, error) {
	data := struct {
		Channel *render.Channel
		Lines   []line
		Full    bool
		Made    time.Time
	}{Lines: lines, Full: full, Made: time.Now()}
	for _, l := range lines {
		if l.Channel != nil {
			data.Channel = l.Channel
		}
	}
	var b bytes.Buffer
	if err := page.Execute(&b, data); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
