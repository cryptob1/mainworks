package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Daily 10 questions as cached by mw loop. The file is private to the
// Coordinator. Only Daily10View is served, never Recent or failure times.
type Daily10Source struct {
	Path  string `json:"path"`
	Line  int    `json:"line,omitempty"`
	Guide string `json:"guide,omitempty"`
	Blob  string `json:"blob,omitempty"`
}

type Daily10Question struct {
	ID          string          `json:"id"`
	Question    string          `json:"question"`
	Options     []string        `json:"options"`
	Answer      int             `json:"answer"`
	Explanation string          `json:"explanation"`
	Sources     []Daily10Source `json:"sources"`
}

type Daily10Set struct {
	Day         string            `json:"day"`
	Revision    string            `json:"revision"`
	GeneratedAt string            `json:"generated_at"`
	Questions   []Daily10Question `json:"questions"`
}

type Daily10Failure struct {
	Day string `json:"day"`
	At  string `json:"at"`
}

type Daily10File struct {
	Set       *Daily10Set       `json:"set,omitempty"`
	Failed    *Daily10Failure   `json:"failed,omitempty"`
	Recent    []string          `json:"recent,omitempty"`
	Conflicts []Daily10Conflict `json:"conflicts,omitempty"`
}

// Daily10Conflict is a guide conflict already reported for maintenance
// review. It names the path and a digest of the reason, never the reason.
type Daily10Conflict struct {
	Path     string `json:"path"`
	Digest   string `json:"digest"`
	Revision string `json:"revision"`
}

// Daily10View is what the dashboard serves. Enabled means a cache path is
// configured for this listener; Set is absent until the first set is made.
type Daily10View struct {
	Enabled   bool        `json:"enabled"`
	Today     string      `json:"today,omitempty"`
	Stale     bool        `json:"stale,omitempty"`
	FailedDay string      `json:"failed_day,omitempty"`
	Set       *Daily10Set `json:"set,omitempty"`
	Documents []string    `json:"documents,omitempty"`
}

// ReadDaily10 reads the cache. A missing file has no set yet.
func ReadDaily10(path string) (Daily10File, error) {
	var f Daily10File
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &f)
	}
	return f, err
}

// Daily10Public dates the set. A set from an earlier day is stale. Guide
// links and blobs are removed, so a listener without the shared document
// reader never shows a broken link.
func Daily10Public(f Daily10File, now time.Time) Daily10View {
	return Daily10PublicLinked(f, now, nil)
}

// Daily10PublicLinked is Daily10Public for a listener with the shared
// document reader. allow reports whether the reader still shares path at
// exactly blob; only then is the link kept. Blobs are never served.
func Daily10PublicLinked(f Daily10File, now time.Time, allow func(path, blob string) bool) Daily10View {
	v := Daily10View{Enabled: true, Today: now.Format(time.DateOnly), Set: daily10PublicSet(f.Set, allow)}
	v.Stale = f.Set != nil && f.Set.Day != v.Today
	if f.Failed != nil {
		v.FailedDay = f.Failed.Day
	}
	return v
}

// daily10PublicSet copies the set without blobs and unauthorized links.
func daily10PublicSet(s *Daily10Set, allow func(path, blob string) bool) *Daily10Set {
	if s == nil {
		return nil
	}
	out := *s
	out.Questions = make([]Daily10Question, len(s.Questions))
	for i, q := range s.Questions {
		q.Sources = slices.Clone(q.Sources)
		for j := range q.Sources {
			src := &q.Sources[j]
			if src.Guide == "" || src.Blob == "" || allow == nil || !allow(src.Path, src.Blob) {
				src.Guide = ""
			} else {
				src.Guide = Daily10GuideLink(src.Path)
			}
			src.Blob = ""
		}
		out.Questions[i] = q
	}
	return &out
}

// Daily10GuideLink opens a repository document on Product, Project guide.
func Daily10GuideLink(path string) string {
	return "/product/guide?doc=" + url.QueryEscape(path)
}

// Daily10Handler serves cached questions. Dashboard listeners can authorize
// document links against main. The standalone archive has no guide service.
// Cached guide links and blobs are never served through it.
func Daily10Handler(path string, now func() time.Time, guides ...GuideService) http.HandlerFunc {
	return daily10Handler(path, now, nil, guides)
}

// Daily10HandlerLinked serves the cached set with the guide links that allow
// still authorizes. The shared document reader wires it.
func Daily10HandlerLinked(path string, now func() time.Time, allow func(path, blob string) bool) http.HandlerFunc {
	return daily10Handler(path, now, allow, nil)
}

// daily10Handler reads a file and never asks a model. Without a path it
// reports disabled.
func daily10Handler(path string, now func() time.Time, allow func(path, blob string) bool, guides []GuideService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !filepath.IsAbs(path) {
			write(w, "application/json", []byte(`{"enabled":false}`))
			return
		}
		f, err := ReadDaily10(path)
		var body []byte
		if err == nil {
			view := Daily10PublicLinked(f, now(), allow)
			if len(guides) != 0 && view.Set != nil {
				g := guides[0]
				cited := map[string]bool{}
				for _, q := range view.Set.Questions {
					for _, source := range q.Sources {
						if strings.HasSuffix(strings.ToLower(source.Path), ".md") || slices.Contains(g.Guidance, source.Path) {
							cited[source.Path] = true
						}
					}
				}
				if len(cited) != 0 {
					if snap, e := g.documents(r.Context(), "", cited); e == nil && snap.Revision == view.Set.Revision {
						for _, doc := range snap.Documents {
							if doc.Ready {
								view.Documents = append(view.Documents, doc.Path)
							}
						}
					}
				}
				for i := range view.Set.Questions {
					q := &view.Set.Questions[i]
					visible := q.Sources[:0]
					for _, source := range q.Sources {
						if !validGuidePath(source.Path) || (!g.Operator && cited[source.Path] && !slices.Contains(view.Documents, source.Path)) {
							continue
						}
						visible = append(visible, source)
					}
					q.Sources = visible
				}
			}
			body, err = json.Marshal(view)
		}
		if err != nil {
			http.Error(w, "Daily 10 unavailable", http.StatusServiceUnavailable)
			return
		}
		write(w, "application/json", body)
	}
}

// RegisterDaily10 serves GET /api/daily10 for the dashboard listener.
func RegisterDaily10(m *http.ServeMux, path string, now func() time.Time, guides ...GuideService) {
	m.HandleFunc("GET /api/daily10", Daily10Handler(path, now, guides...))
}

// daily10Tag loads the header control on a page served elsewhere.
var daily10Tag = []byte(`<script defer src="/daily10.js"></script>`)

// WithDaily10 adds the Daily 10 control to an HTML page from another
// handler, such as the private Lead conversation, before its </head>.
func WithDaily10(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		page := &capturedPage{header: w.Header()}
		next(page, r)
		if page.code == 0 {
			page.code = http.StatusOK
		}
		body := page.body.Bytes()
		kind := w.Header().Get("Content-Type")
		if kind == "" {
			kind = http.DetectContentType(body)
		}
		if page.code == http.StatusOK && strings.HasPrefix(kind, "text/html") && !bytes.Contains(body, []byte("/daily10.js")) {
			body = bytes.Replace(body, []byte("</head>"), append(append([]byte{}, daily10Tag...), "</head>"...), 1)
		}
		w.Header().Del("Content-Length")
		w.WriteHeader(page.code)
		w.Write(body)
	}
}

// capturedPage buffers one response so WithDaily10 can edit it.
type capturedPage struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (c *capturedPage) Header() http.Header { return c.header }

func (c *capturedPage) WriteHeader(code int) {
	if c.code == 0 {
		c.code = code
	}
}

func (c *capturedPage) Write(p []byte) (int, error) {
	if c.code == 0 {
		c.code = http.StatusOK
	}
	return c.body.Write(p)
}
