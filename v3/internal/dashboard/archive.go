package dashboard

import (
	"bytes"
	_ "embed"
	"html/template"
	"net/http"
	"os"
	"time"
)

//go:embed archive.html
var archiveHTML []byte

// The private archive listener does not serve dashboard assets, so the
// styles and the Daily 10 header control are inlined.
var archivePage = bytes.Replace(bytes.Replace(archiveHTML, []byte("/*dashboard*/"), styles, 1),
	[]byte("<!--daily10-->"), append(append([]byte("<script>"), daily10Script...), "</script>"...), 1)

func Archive(features template.HTML) http.HandlerFunc {
	body := bytes.Replace(archivePage, []byte("<!--product-->"), []byte(features), 1)
	// The listener is private, like mw operator, so it reads the same cache.
	daily10 := Daily10Handler(os.Getenv("MW_DAILY10_FILE"), time.Now)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/daily10" && r.Method == http.MethodGet {
			daily10(w, r)
			return
		}
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		write(w, "text/html", body)
	}
}
