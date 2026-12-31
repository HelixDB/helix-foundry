package sourceaccess

import "github.com/helixdb/helix-foundry/backend/pkg/lru"

// ForgetVersions empties the package's cache of versions, so a test reads
// every version afresh.
func ForgetVersions() { versionCache = lru.New[cachedVersion](versionCacheCap, nil) }

// VersionCacheCap is how many versions the cache keeps.
const VersionCacheCap = versionCacheCap

// CachedVersions is how many versions the cache holds.
func CachedVersions() int { return versionCache.Len() }
