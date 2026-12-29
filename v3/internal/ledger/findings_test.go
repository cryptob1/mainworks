package ledger

import (
	"crypto/rand"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// A forged receipt records nothing, and offering the file without a
// confirmed receipt never counts as sent. A confirmed receipt records only
// the findings the request named as delivered; dispositions for the others
// never count and they keep travelling. Confirmed findings stop travelling.
func TestLateFindingsReceipt(t *testing.T) {
	url := os.Getenv("MW_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set MW_TEST_DATABASE_URL to a disposable database")
	}
	ctx := t.Context()
	s, err := Open(ctx, url, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	other, err := Open(ctx, url, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// The findings tables carry no foreign keys, so an existing TRUNCATE or
	// DROP of mw3_work keeps working.
	var refs int
	must(s.db.QueryRow(ctx, `SELECT count(*) FROM pg_constraint WHERE contype='f' AND conrelid IN ('mw3_findings'::regclass,'mw3_finding_deliveries'::regclass)`).Scan(&refs))
	if refs != 0 {
		t.Fatal("findings tables reference other tables", refs)
	}
	status := func(workID int64, f Finding) FindingStatus {
		t.Helper()
		list, err := s.Findings(ctx, workID)
		must(err)
		for _, st := range list {
			if st.ID == f.ID {
				return st
			}
		}
		t.Fatalf("finding %d missing", f.ID)
		return FindingStatus{}
	}
	w, err := s.Create(ctx, "invoice", "Only the owner downloads an invoice", 0, 1)
	must(err)
	f, err := s.AddFinding(ctx, w.ID, "abcdef1", "operator", "1. Bob can read Alice's invoice")
	must(err)
	for _, bad := range [][3]string{{"HEAD", "operator", "x"}, {"abcdef1", "model", "x"}, {"abcdef1", "operator", " "}} {
		if _, err = s.AddFinding(ctx, w.ID, bad[0], bad[1], bad[2]); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	if _, err = other.AddFinding(ctx, w.ID, "abcdef1", "operator", "leak"); err == nil {
		t.Fatal("another project reached this work item")
	}
	if st := status(w.ID, f); st.Builder.State != "queued" || st.Reviewer.State != "queued" {
		t.Fatalf("%+v", st)
	}
	a, err := s.Claim(ctx, w.ID, time.Minute)
	must(err)
	text, d := a.LateFindingsBundle()
	if !strings.Contains(text, "    1. Bob can read Alice's invoice\n") || len(d.IDs) != 1 || d.IDs[0] != f.ID {
		t.Fatal(text, d)
	}
	// A forged receipt records nothing even with a claimed acknowledgement.
	forged := d
	forged.Receipt, forged.Ack, forged.Confirmed, forged.Delivered = "forged", map[int64]string{f.ID: "done"}, true, d.IDs
	must(s.Finish(ctx, a, Result{Outcome: "retry", Findings: &forged}))
	if st := status(w.ID, f); st.Builder.State != "queued" {
		t.Fatalf("a forged receipt counted: %+v", st.Builder)
	}

	// Offering the file without a confirmed receipt stays unconfirmed: it is
	// reported as offered and the receipt is not verifiable as delivery.
	a, err = s.Claim(ctx, w.ID, time.Minute)
	must(err)
	_, d = a.LateFindingsBundle()
	must(s.Finish(ctx, a, Result{Outcome: "retry", Findings: &d}))
	if st := status(w.ID, f); st.Builder.State != "offered" {
		t.Fatalf("%+v", st.Builder)
	}
	if _, err = s.VerifyFindingsReceipt(ctx, w.ID, d.Receipt); err == nil {
		t.Fatal("an unconfirmed delivery verified as delivered")
	}

	// A confirmed receipt with a disposition acknowledges the finding and
	// stops its travel. Dispositions for findings never offered are ignored.
	a, err = s.Claim(ctx, w.ID, time.Minute)
	must(err)
	_, d = a.LateFindingsBundle()
	d.Confirmed, d.Delivered = true, d.IDs
	d.Ack = map[int64]string{f.ID: "fixed in the repair", f.ID + 1000: "ignored"}
	must(s.Finish(ctx, a, Result{Outcome: "retry", Findings: &d}))
	if st := status(w.ID, f); st.Builder.State != "acknowledged" || st.Builder.Disposition != "fixed in the repair" {
		t.Fatalf("%+v", st.Builder)
	}
	if r, err := s.VerifyFindingsReceipt(ctx, w.ID, d.Receipt); err != nil || r.Role != "Builder" || r.Epoch != a.Epoch || r.Revision == "" || !slices.Equal(r.IDs, []int64{f.ID}) {
		t.Fatal(r, err)
	}
	if _, err = other.VerifyFindingsReceipt(ctx, w.ID, d.Receipt); err == nil {
		t.Fatal("another project verified this receipt")
	}
	if a, err = s.Claim(ctx, w.ID, time.Minute); err != nil || len(a.LateFindings) != 0 {
		t.Fatal("acknowledged finding delivered again", err)
	}

	// A request that names only some findings as delivered confirms only
	// those. The rest stay offered, keep no disposition and travel again.
	w2, err := s.Create(ctx, "partial", "Two reports", 0, 1)
	must(err)
	one, err := s.AddFinding(ctx, w2.ID, "abcdef1", "operator", "first report")
	must(err)
	two, err := s.AddFinding(ctx, w2.ID, "abcdef1", "lead", "second report")
	must(err)
	a, err = s.Claim(ctx, w2.ID, time.Minute)
	must(err)
	_, d = a.LateFindingsBundle()
	if !slices.Equal(d.IDs, []int64{one.ID, two.ID}) {
		t.Fatal(d.IDs)
	}
	d.Confirmed, d.Delivered = true, []int64{one.ID}
	d.Ack = map[int64]string{one.ID: "seen", two.ID: "never delivered"}
	must(s.Finish(ctx, a, Result{Outcome: "retry", Findings: &d}))
	if st := status(w2.ID, one); st.Builder.State != "acknowledged" {
		t.Fatalf("%+v", st.Builder)
	}
	if st := status(w2.ID, two); st.Builder.State != "offered" || st.Builder.Disposition != "" {
		t.Fatalf("an undelivered finding was confirmed: %+v", st.Builder)
	}
	if r, err := s.VerifyFindingsReceipt(ctx, w2.ID, d.Receipt); err != nil || !slices.Equal(r.IDs, []int64{one.ID}) || len(r.Offered) != 2 {
		t.Fatal(r, err)
	}
	a, err = s.Claim(ctx, w2.ID, time.Minute)
	must(err)
	if len(a.LateFindings) != 1 || a.LateFindings[0].ID != two.ID {
		t.Fatal("pending findings", a.LateFindings)
	}

	// A bundle never exceeds its bound: the oldest findings that fit travel
	// together, later ones wait for the next request.
	w3, err := s.Create(ctx, "bulk", "Many reports", 0, 1)
	must(err)
	var oldest Finding
	for i := 0; i < 8; i++ {
		f, err := s.AddFinding(ctx, w3.ID, "abcdef1", "operator", fmt.Sprintf("%d %s", i, strings.Repeat("x", 15000)))
		must(err)
		if i == 0 {
			oldest = f
		}
	}
	a, err = s.Claim(ctx, w3.ID, time.Minute)
	must(err)
	text, _ = a.LateFindingsBundle()
	if n := len(a.LateFindings); n == 0 || n >= 8 || a.LateFindings[0].ID != oldest.ID || len(text) > 100<<10 {
		t.Fatal("bundle exceeds its bound", n, len(text))
	}
}
