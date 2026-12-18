package editpermissions

import (
	"testing"
	"time"
)

func TestGrantAndCheck(t *testing.T) {
	cache := &Cache{}
	path := "/Users/me/.config/foo.toml"
	if cache.HasValidGrant(path) {
		t.Fatal("grant before granting")
	}
	cache.Grant(path)
	if !cache.HasValidGrant(path) {
		t.Fatal("grant not seen")
	}
}

func TestDifferentPathsAreIndependent(t *testing.T) {
	cache := &Cache{}
	a, b := "/etc/hosts", "/etc/resolv.conf"
	cache.Grant(a)
	if !cache.HasValidGrant(a) || cache.HasValidGrant(b) {
		t.Fatal("paths not independent")
	}
}

func TestRoundtripJSON(t *testing.T) {
	cache := &Cache{}
	cache.Grant("/some/file.toml")
	data, err := cache.ToJSON()
	if err != nil {
		t.Fatal(err)
	}
	restored, err := FromJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	if !restored.HasValidGrant("/some/file.toml") {
		t.Fatal("grant lost")
	}
}

func TestExpiredGrantIsInvalid(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	cache := &Cache{Now: func() time.Time { return now }}
	cache.Grant("/expired/file.toml")

	now = now.Add(2 * time.Hour)
	if cache.HasValidGrant("/expired/file.toml") {
		t.Fatal("expired grant still valid")
	}
}
