package schedule

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLocalZone(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "localtime")
	if err := os.Symlink("/usr/share/zoneinfo/Europe/Paris", link); err != nil {
		t.Fatal(err)
	}
	none := filepath.Join(dir, "none")
	for _, c := range []struct {
		tz, link, want string
		ok             bool
	}{
		{"America/Los_Angeles", link, "America/Los_Angeles", true},
		{":Asia/Tokyo", none, "Asia/Tokyo", true},
		{"", link, "Europe/Paris", true},
		{"Nowhere/Land", link, "Europe/Paris", true},
		{"", none, "UTC", false},
	} {
		if got, ok := localZone(c.tz, c.link); got != c.want || ok != c.ok {
			t.Errorf("localZone(%q, %s) = %q, %v; want %q, %v", c.tz, c.link, got, ok, c.want, c.ok)
		}
	}
}
