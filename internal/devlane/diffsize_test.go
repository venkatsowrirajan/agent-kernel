package devlane

import "testing"

func TestParseNumstat(t *testing.T) {
	out := "3\t1\tmain.go\x00" + "-\t-\tlogo.png\x00" + "2\t2\t\x00old/name.go\x00new/name.go\x00" +
		"500\t0\tgo.sum\x00" + "40\t0\tvendor/x/y.go\x00" + "7\t0\tsub/yarn.lock\x00"
	st, err := parseNumstat(out, []string{"go.sum", "vendor/**", "*.lock"})
	if err != nil || st.Lines != 8 || st.Files != 3 {
		t.Fatalf("got %+v, %v; want 8 lines in 3 files", st, err)
	}
	if st, _ := parseNumstat(out, nil); st.Lines != 555 || st.Files != 6 {
		t.Fatalf("without exclusions got %+v", st)
	}
	if _, err := parseNumstat("x\ty\n", nil); err == nil {
		t.Fatal("malformed output accepted")
	}
}

func TestExcludedPath(t *testing.T) {
	for _, c := range []struct {
		path, glob string
		want       bool
	}{
		{"go.sum", "go.sum", true},
		{"tools/go.sum", "go.sum", true},
		{"api/gen/x.pb.go", "api/gen/*.pb.go", true},
		{"x.pb.go", "api/gen/*.pb.go", false},
		{"vendor/a/b.go", "vendor/**", true},
		{"vendorx/b.go", "vendor/**", false},
		{"main.go", "*.lock", false},
	} {
		if got := ExcludedPath(c.path, []string{c.glob}); got != c.want {
			t.Errorf("ExcludedPath(%q, %q) = %v", c.path, c.glob, got)
		}
	}
}
