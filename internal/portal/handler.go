package portal

import (
	"html/template"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/repair"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

// Handler serves the portal and supervision pages.
type Handler struct {
	store        *watch.Store
	history      *repair.History
	links        LinkSource
	groupsHeader string
	Now          func() time.Time
	mux          *http.ServeMux
}

// NewHandler creates the portal HTTP handler.
func NewHandler(store *watch.Store, history *repair.History, links LinkSource, groupsHeader string) http.Handler {
	h := &Handler{
		store:        store,
		history:      history,
		links:        links,
		groupsHeader: groupsHeader,
		Now:          time.Now,
		mux:          http.NewServeMux(),
	}
	h.mux.HandleFunc("/healthz", h.handleHealthz)
	h.mux.HandleFunc("/supervision", h.handleSupervision)
	h.mux.HandleFunc("/", h.handleRoot)
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

func (h *Handler) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}

func (h *Handler) handleRoot(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	groups := h.groups(r)
	if !hasAny(groups, "portail", "superadmin") {
		h.forbidden(w)
		return
	}
	links := []Link{}
	if h.links != nil {
		links = h.links.Links()
	}
	type group struct {
		Name  string
		Links []Link
	}
	by := map[string][]Link{}
	order := []string{}
	for _, l := range links {
		g := l.Group
		if _, ok := by[g]; !ok {
			order = append(order, g)
		}
		by[g] = append(by[g], l)
	}
	sort.Strings(order)
	groupsOut := make([]group, 0, len(order))
	for _, name := range order {
		ls := by[name]
		sort.Slice(ls, func(i, j int) bool { return ls[i].Name < ls[j].Name })
		groupsOut = append(groupsOut, group{Name: name, Links: ls})
	}
	render(w, rootTmpl, map[string]any{"Groups": groupsOut})
}

func (h *Handler) handleSupervision(w http.ResponseWriter, r *http.Request) {
	groups := h.groups(r)
	if !hasAny(groups, "superadmin") {
		h.forbidden(w)
		return
	}
	now := h.Now()
	type appRow struct {
		Namespace   string
		Name        string
		Kind        string
		Healthy     bool
		Reason      string
		Since       string
		RepairsHour int
	}
	rows := []appRow{}
	if h.store != nil {
		for _, s := range h.store.Snapshot() {
			count := 0
			if h.history != nil {
				count = h.history.CountSince(s.Key, now.Add(-1*time.Hour))
			}
			rows = append(rows, appRow{
				Namespace:   s.Key.Namespace,
				Name:        s.Key.Name,
				Kind:        s.Key.Kind,
				Healthy:     s.Healthy,
				Reason:      s.Reason,
				Since:       s.Since.UTC().Format(time.RFC3339),
				RepairsHour: count,
			})
		}
	}
	entries := []repair.Entry{}
	if h.history != nil {
		entries = h.history.Entries()
		if len(entries) > 100 {
			entries = entries[:100]
		}
	}
	render(w, supervisionTmpl, map[string]any{"Rows": rows, "Entries": entries, "Now": now.UTC().Format(time.RFC3339)})
}

func (h *Handler) groups(r *http.Request) map[string]bool {
	out := map[string]bool{}
	raw := r.Header.Get(h.groupsHeader)
	for _, part := range strings.Split(raw, ",") {
		v := strings.TrimSpace(part)
		if v != "" {
			out[v] = true
		}
	}
	return out
}

func hasAny(groups map[string]bool, allowed ...string) bool {
	for _, a := range allowed {
		if groups[a] {
			return true
		}
	}
	return false
}

func (h *Handler) forbidden(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_ = forbiddenTmpl.Execute(w, nil)
}

func render(w http.ResponseWriter, tmpl *template.Template, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = tmpl.Execute(w, data)
}

var forbiddenTmpl = template.Must(template.New("forbidden").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Forbidden</title></head><body><h1>403 Forbidden</h1><p>Access denied.</p></body></html>`))

var rootTmpl = template.Must(template.New("root").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Devzone Portal</title>
<style>body{font-family:sans-serif;margin:2rem;max-width:900px}h2{margin-top:1.5rem}ul{padding-left:1.2rem}li{margin:.4rem 0}.desc{color:#555}</style>
</head><body><h1>Devzone Portal</h1>
{{if not .Groups}}<p>No services available.</p>{{end}}
{{range .Groups}}<h2>{{if .Name}}{{.Name}}{{else}}Services{{end}}</h2><ul>
{{range .Links}}<li><a href="{{.URL}}">{{.Name}}</a>{{if .Description}} <span class="desc">— {{.Description}}</span>{{end}}</li>{{end}}
</ul>{{end}}
</body></html>`))

var supervisionTmpl = template.Must(template.New("supervision").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta http-equiv="refresh" content="15"><title>Supervision</title>
<style>body{font-family:sans-serif;margin:2rem}table{border-collapse:collapse;width:100%;margin-bottom:2rem}th,td{border:1px solid #ddd;padding:.4rem .6rem;text-align:left}th{background:#f5f5f5}.bad{color:#b00;font-weight:bold}.ok{color:#070}</style>
</head><body><h1>Supervision</h1><p>Updated: {{.Now}}</p>
<h2>Applications</h2>
<table><thead><tr><th>Namespace</th><th>Name</th><th>Kind</th><th>Status</th><th>Reason</th><th>Since</th><th>Repairs (1h)</th></tr></thead><tbody>
{{range .Rows}}<tr><td>{{.Namespace}}</td><td>{{.Name}}</td><td>{{.Kind}}</td><td>{{if .Healthy}}<span class="ok">Healthy</span>{{else}}<span class="bad">Error</span>{{end}}</td><td>{{.Reason}}</td><td>{{.Since}}</td><td>{{.RepairsHour}}</td></tr>{{end}}
</tbody></table>
<h2>History (last 100)</h2>
<table><thead><tr><th>Time</th><th>Namespace</th><th>Name</th><th>Action</th><th>Reason</th><th>Result</th><th>Dry-run</th></tr></thead><tbody>
{{range .Entries}}<tr><td>{{.Time.UTC.Format "2006-01-02T15:04:05Z07:00"}}</td><td>{{.Key.Namespace}}</td><td>{{.Key.Name}}</td><td>{{.Action}}</td><td>{{.Reason}}</td><td>{{.Result}}</td><td>{{.DryRun}}</td></tr>{{end}}
</tbody></table>
</body></html>`))
