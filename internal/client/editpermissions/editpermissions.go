// Package editpermissions caches session-scoped permission grants for file
// edits: when the user chooses "allow this file for this session", later edits
// to the same file skip the prompt until the grant expires (one hour).
//
// Grants persist as JSON in session metadata. Ports upstream
// client/src/edit_permissions.rs.
package editpermissions

import (
	"encoding/json"
	"time"
)

// MetadataKey is the session metadata key for persistence.
const MetadataKey = "edit_permissions"

// TTL is how long a session-scoped edit permission remains valid.
const TTL = time.Hour

// Cache is the set of per-file grants.
type Cache struct {
	Grants map[string]int64 `json:"grants"` // canonical path -> unix millis
	// Now is the clock, injected for tests. Nil means time.Now.
	Now func() time.Time `json:"-"`
}

func (c *Cache) nowMS() int64 {
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	return now().UnixMilli()
}

// Grant records a permission grant for a file.
func (c *Cache) Grant(path string) {
	if c.Grants == nil {
		c.Grants = map[string]int64{}
	}
	c.Grants[path] = c.nowMS()
}

// HasValidGrant reports a non-expired grant for a file.
func (c *Cache) HasValidGrant(path string) bool {
	grantedAt, ok := c.Grants[path]
	if !ok {
		return false
	}
	return c.nowMS()-grantedAt < TTL.Milliseconds()
}

// ToJSON serializes for session metadata.
func (c *Cache) ToJSON() (string, error) {
	data, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// FromJSON restores from session metadata.
func FromJSON(data string) (*Cache, error) {
	cache := &Cache{}
	if err := json.Unmarshal([]byte(data), cache); err != nil {
		return nil, err
	}
	if cache.Grants == nil {
		cache.Grants = map[string]int64{}
	}
	return cache, nil
}
