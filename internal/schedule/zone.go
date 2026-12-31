package schedule

import (
	"os"
	"strings"
	"time"
)

// LocalZone is the IANA name of the user's zone: TZ when it names one, else
// the zone /etc/localtime links to. ok is false when neither does, and the
// zone is then UTC.
func LocalZone() (name string, ok bool) {
	return localZone(os.Getenv("TZ"), "/etc/localtime")
}

func localZone(tz, link string) (string, bool) {
	if tz = strings.TrimPrefix(tz, ":"); tz != "" && !strings.HasPrefix(tz, "/") {
		if _, err := time.LoadLocation(tz); err == nil {
			return tz, true
		}
	}
	if target, err := os.Readlink(link); err == nil {
		if _, name, found := strings.Cut(target, "zoneinfo/"); found {
			if _, err := time.LoadLocation(name); err == nil {
				return name, true
			}
		}
	}
	return "UTC", false
}
