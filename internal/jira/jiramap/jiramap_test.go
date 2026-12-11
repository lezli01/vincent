package jiramap

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lezli01/vincent/internal/issuestate"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func status(name, key string) *Status {
	return &Status{Name: name, StatusCategory: StatusCategory{Key: key}}
}

func res(name string) *Named { return &Named{Name: name} }

// TestFromJira: closed iff the status category is done (task 172): the
// resolution never decides openness.
func TestFromJira(t *testing.T) {
	cases := []struct {
		name string
		f    Fields
		want issuestate.State
	}{
		{"no status", Fields{}, issuestate.Open},
		{"to do", Fields{Status: status("To Do", "new")}, issuestate.Open},
		{"in progress", Fields{Status: status("In Progress", "indeterminate")}, issuestate.Open},
		{"done", Fields{Status: status("Done", "done")}, issuestate.Closed},
		{"done with a resolution", Fields{Status: status("Done", "done"), Resolution: res("Won't Do")}, issuestate.Closed},
		{"open with a stale resolution", Fields{Status: status("Reopened", "new"), Resolution: res("Fixed")}, issuestate.Open},
	}
	for _, c := range cases {
		if got := FromJira(c.f); got != c.want {
			t.Errorf("%s: FromJira = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestStatusText: the tracker's own words, status then resolution.
func TestStatusText(t *testing.T) {
	cases := []struct {
		f    Fields
		want string
	}{
		{Fields{}, ""},
		{Fields{Status: status("Done", "done")}, "Done"},
		{Fields{Status: status("Done", "done"), Resolution: res("Won't Do")}, "Done · Won't Do"},
		{Fields{Status: status(" ", "done"), Resolution: res("Duplicate")}, "Duplicate"},
		{Fields{Status: status("Closed", "done"), Resolution: res(" ")}, "Closed"},
	}
	for _, c := range cases {
		if got := StatusText(c.f); got != c.want {
			t.Errorf("StatusText(%+v) = %q, want %q", c.f, got, c.want)
		}
	}
}

func TestKindSeed(t *testing.T) {
	for in, want := range map[string]string{
		"Bug":                        "bug",
		"Task":                       "task",
		"Story":                      "story",
		"Epic":                       "epic",
		"Sub-task":                   "sub-task",
		"New Feature":                "new-feature",
		"  Tech   Debt ":             "tech-debt",
		"1Thing":                     "",
		"Ä":                          "",
		"":                           "",
		strings.Repeat("a", 40):      "",
		strings.Repeat("a", 32):      strings.Repeat("a", 32),
		"Bug/Defect":                 "",
		"under_score":                "under_score",
		"Improvement (customer req)": "",
	} {
		if got := KindSeed(in); got != want {
			t.Errorf("KindSeed(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLabels(t *testing.T) {
	ok := strings.Repeat("a", 64)
	long := strings.Repeat("b", 65)
	kept, dropped := Labels([]string{"x", ok, long, "y", long})
	if !reflect.DeepEqual(kept, []string{"x", ok, "y"}) || dropped != 2 {
		t.Errorf("Labels = %v, %d; want [x <64> y], 2", kept, dropped)
	}
	if kept, dropped := Labels(nil); kept != nil || dropped != 0 {
		t.Errorf("Labels(nil) = %v, %d", kept, dropped)
	}
}

func fullFields() Fields {
	return Fields{
		Status:     status("Won't do", CategoryDone),
		Resolution: res("Won't do"),
		IssueType:  res("Bug"),
		Priority:   res("High"),
		Assignee:   &User{DisplayName: "Ada Lovelace", AccountID: "5b10a2844c20165700ede21g"},
		Reporter:   &User{DisplayName: "Charles Babbage", AccountID: "5b10ac8d82e05b22cc7d4ef5"},
		Parent:     &IssueRef{Key: "ABC-10"},
		IssueLinks: []IssueLink{
			{Type: LinkType{Name: "Duplicate"}, OutwardIssue: &IssueRef{Key: "ABC-1"}},
			{Type: LinkType{Name: "Blocks"}, InwardIssue: &IssueRef{Key: "ABC-7"}},
		},
		Components:     []Named{{Name: "api"}, {Name: "web"}},
		Labels:         []string{"triage"},
		Created:        "2024-03-05T10:11:12.345+0100",
		ResolutionDate: "2024-03-06T08:00:00.000+0000",
	}
}

func TestRemoteJSONGolden(t *testing.T) {
	got := RemoteJSON("ABC-42", fullFields())
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, got, "", "  "); err != nil {
		t.Fatalf("RemoteJSON is not JSON: %v", err)
	}
	pretty.WriteByte('\n')
	path := filepath.Join("testdata", "remote_json.golden")
	if *update {
		if err := os.WriteFile(path, pretty.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Git may check the golden out with CRLF on Windows.
	want = bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n"))
	if !bytes.Equal(pretty.Bytes(), want) {
		t.Errorf("RemoteJSON mismatch; run with -update to see the diff.\ngot:\n%s\nwant:\n%s", pretty.Bytes(), want)
	}
	if again := RemoteJSON("ABC-42", fullFields()); !bytes.Equal(again, got) {
		t.Error("RemoteJSON is not deterministic")
	}
}

// TestRemoteJSONSnapshotKeys decodes the record the way
// internal/store/issuesnapshot.go's remoteDetail does — the same tags,
// restated because this package does not import the store — and checks the
// GitHub-named keys land.
func TestRemoteJSONSnapshotKeys(t *testing.T) {
	var detail struct {
		Key       string    `json:"key"`
		State     string    `json:"state"`
		Assignee  string    `json:"assignee"`
		Assignees []string  `json:"assignees"`
		CreatedAt time.Time `json:"created_at"`
	}
	raw := RemoteJSON("ABC-42", fullFields())
	if err := json.Unmarshal(raw, &detail); err != nil {
		t.Fatalf("snapshot decode: %v", err)
	}
	// store.RemotePayloadKey reads the display key from here (review F3).
	if detail.Key != "ABC-42" {
		t.Errorf("key = %q, want ABC-42", detail.Key)
	}
	if detail.State != "closed" {
		t.Errorf("state = %q, want closed", detail.State)
	}
	if !reflect.DeepEqual(detail.Assignees, []string{"Ada Lovelace"}) || detail.Assignee != "Ada Lovelace" {
		t.Errorf("assignee(s) = %q, %v", detail.Assignee, detail.Assignees)
	}
	if want := time.Date(2024, 3, 5, 9, 11, 12, 345e6, time.UTC); !detail.CreatedAt.Equal(want) {
		t.Errorf("created_at = %v, want %v", detail.CreatedAt, want)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"key", "state", "created_at", "assignees"} {
		if _, ok := keys[k]; !ok {
			t.Errorf("remote_json lacks %q", k)
		}
	}

	// An open, unassigned issue with an unparsable date still writes
	// state and omits what it cannot say.
	raw = RemoteJSON("ABC-43", Fields{Status: status("To Do", CategoryNew), Created: "yesterday"})
	keys = nil
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	if string(keys["key"]) != `"ABC-43"` {
		t.Errorf("key = %s, want \"ABC-43\"", keys["key"])
	}
	if string(keys["state"]) != `"open"` {
		t.Errorf("state = %s, want \"open\"", keys["state"])
	}
	for _, k := range []string{"created_at", "assignees", "assignee"} {
		if _, ok := keys[k]; ok {
			t.Errorf("open record carries %q", k)
		}
	}
}

// TestIsALeaf: the package depends on the standard library and
// internal/issuestate alone, so the Jira client and the issue source can
// both import it without a cycle. `go list -deps` sees transitive imports.
func TestIsALeaf(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not on PATH")
	}
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	for _, dep := range strings.Fields(string(out)) {
		if !strings.HasPrefix(dep, "github.com/lezli01/vincent/") {
			continue
		}
		if !strings.HasSuffix(dep, "/internal/issuestate") && !strings.HasSuffix(dep, "/internal/jira/jiramap") {
			t.Errorf("internal/jira/jiramap depends on %s; it may import only internal/issuestate", dep)
		}
	}
}
