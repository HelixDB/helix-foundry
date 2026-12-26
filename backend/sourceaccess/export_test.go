package sourceaccess

import (
	"container/list"
)

// ForgetVersions empties the package's cache of versions, so a test reads
// every version afresh.
func ForgetVersions() {
	versionCache.mu.Lock()
	defer versionCache.mu.Unlock()
	versionCache.byID, versionCache.order = map[string]*list.Element{}, list.New()
}

// VersionCacheCap is how many versions the cache keeps.
const VersionCacheCap = versionCacheCap

// CachedVersions is how many versions the cache holds.
func CachedVersions() int {
	versionCache.mu.Lock()
	defer versionCache.mu.Unlock()
	return versionCache.order.Len()
}
