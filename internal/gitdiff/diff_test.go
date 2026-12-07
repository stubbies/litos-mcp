package gitdiff_test

import (
	"strings"
	"testing"

	"github.com/stubbies/litos-mcp/internal/gitdiff"
)

func TestParseUnifiedDiff_MultiFileAndHunkShapes(t *testing.T) {
	diff := `diff --git a/src/billing/billing.go b/src/billing/billing.go
index 111..222 100644
--- a/src/billing/billing.go
+++ b/src/billing/billing.go
@@ -10 +10 @@
-old
+new
@@ -20,0 +21,2 @@
+lineA
+lineB
diff --git a/src/handlers/payment.go b/src/handlers/payment.go
index 333..444 100644
--- a/src/handlers/payment.go
+++ b/src/handlers/payment.go
@@ -15,2 +15,0 @@
-gone1
-gone2
@@ -40,1 +38,1 @@
-oldcall
+newcall
diff --git a/obsolete.go b/obsolete.go
deleted file mode 100644
index 555..000
--- a/obsolete.go
+++ /dev/null
@@ -1,3 +0,0 @@
-package obsolete
-
-func Gone() {}
`

	changes, err := gitdiff.ParseUnifiedDiff(strings.NewReader(diff))
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 3 {
		t.Fatalf("len(changes) = %d, want 3: %+v", len(changes), changes)
	}

	byPath := map[string]gitdiff.FileChange{}
	for _, ch := range changes {
		byPath[ch.Path] = ch
	}

	billing := byPath["src/billing/billing.go"]
	if billing.Deleted {
		t.Fatal("billing should not be deleted")
	}
	if len(billing.Spans) != 2 {
		t.Fatalf("billing spans = %+v, want 2", billing.Spans)
	}
	if billing.Spans[0] != (gitdiff.LineSpan{Start: 10, End: 10}) {
		t.Fatalf("single-line hunk = %+v, want L10-10", billing.Spans[0])
	}
	if billing.Spans[1] != (gitdiff.LineSpan{Start: 21, End: 22}) {
		t.Fatalf("addition hunk = %+v, want L21-22", billing.Spans[1])
	}

	payment := byPath["src/handlers/payment.go"]
	if len(payment.Spans) != 1 {
		t.Fatalf("payment spans = %+v (pure deletion should omit +0 span)", payment.Spans)
	}
	if payment.Spans[0] != (gitdiff.LineSpan{Start: 38, End: 38}) {
		t.Fatalf("payment span = %+v, want L38-38", payment.Spans[0])
	}

	obsolete := byPath["obsolete.go"]
	if !obsolete.Deleted {
		t.Fatal("obsolete.go should be marked deleted")
	}
	if len(obsolete.Spans) != 0 {
		t.Fatalf("deleted file should have no spans, got %+v", obsolete.Spans)
	}
}

func TestParseUnifiedDiff_PureDeletionHunk(t *testing.T) {
	diff := `--- a/x.go
+++ b/x.go
@@ -15,3 +15,0 @@
-a
-b
-c
`
	changes, err := gitdiff.ParseUnifiedDiff(strings.NewReader(diff))
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || changes[0].Path != "x.go" {
		t.Fatalf("changes = %+v", changes)
	}
	if len(changes[0].Spans) != 0 {
		t.Fatalf("pure deletion +15,0 should yield no spans, got %+v", changes[0].Spans)
	}
}

func TestValidateBaseRef_RejectsFlagInjection(t *testing.T) {
	cases := []string{
		"--output=/tmp/x",
		"-u",
		"--no-index",
		"HEAD; rm -rf /",
		"main bad",
	}
	for _, ref := range cases {
		if err := gitdiff.ValidateBaseRef(ref); err == nil {
			t.Fatalf("ValidateBaseRef(%q) = nil, want error", ref)
		}
	}

	ok := []string{"", "HEAD", "main", "origin/main", "HEAD~3", "main@{upstream}", "v1.2.3"}
	for _, ref := range ok {
		if err := gitdiff.ValidateBaseRef(ref); err != nil {
			t.Fatalf("ValidateBaseRef(%q): %v", ref, err)
		}
	}
}
