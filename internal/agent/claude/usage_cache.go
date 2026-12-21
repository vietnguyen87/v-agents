package claude

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/agent/hookclient"
)

// Claude Code keeps the plan usage it last fetched for the signed-in account in
// ~/.claude.json (an internal format, verified with Claude Code 2.1.334):
//
//	{"oauthAccount":{"accountUuid":…,…},
//	 "cachedUsageUtilization":{"fetchedAtMs":…,"accountUuid":…,"utilization":{
//	   "five_hour":{"utilization":2,"resets_at":"2026-12-21T05:40:00+00:00",…},
//	   "seven_day":{…},…}}}
//
// Claude Code refreshes it when it reads the usage (its usage panel, for one), not on every
// request, so a reading can be hours old: ObservedAt is fetchedAtMs, never the read time.
type usageCacheFile struct {
	OAuthAccount *struct {
		AccountUUID string `json:"accountUuid"`
	} `json:"oauthAccount"`
	Cached *struct {
		FetchedAtMs int64                      `json:"fetchedAtMs"`
		AccountUUID string                     `json:"accountUuid"`
		Utilization map[string]json.RawMessage `json:"utilization"` // values of mixed types
	} `json:"cachedUsageUtilization"`
}

type usageCacheWindow struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    string   `json:"resets_at"`
}

// cacheWindows are the windows read from the cache. Their names are the status line's, so a
// reading from either source replaces the other's when it is newer.
var cacheWindows = []struct {
	name    string
	minutes int
}{{"five_hour", 300}, {"seven_day", 10080}}

// maxConfigRead bounds the read of ~/.claude.json (about 300 KB on a busy machine).
const maxConfigRead = 16 << 20

// LocalLimits reads the plan limits Claude keeps outside hostd's tasks: the cache in
// ~/.claude.json (cachedLimits) and the status line file of Claude sessions hostd did not
// start (StatusLineFile). Both readings are returned; the limit store keeps the newer one of
// each window. Neither source is an error when missing or in an unknown format.
func (p *Provider) LocalLimits() ([]agent.Limit, error) {
	cached, cerr := cacheLimits()
	line, lerr := hookclient.ReadLimitsFile(p.StatusLineFile)
	return append(cached, line...), errors.Join(cerr, lerr)
}

// cacheLimits reads ~/.claude.json: nil when there is no cache, the cache belongs to another
// account than the signed-in one, or the format is not the one above.
func cacheLimits() ([]agent.Limit, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, nil
	}
	path := filepath.Join(home, ".claude.json")
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, err
	case !fi.Mode().IsRegular() || fi.Size() > maxConfigRead:
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return cachedLimits(raw), nil
}

func cachedLimits(raw []byte) []agent.Limit {
	var f usageCacheFile
	if json.Unmarshal(raw, &f) != nil || f.Cached == nil || f.OAuthAccount == nil ||
		f.Cached.AccountUUID == "" || f.Cached.AccountUUID != f.OAuthAccount.AccountUUID || f.Cached.FetchedAtMs <= 0 {
		return nil
	}
	observed := time.UnixMilli(f.Cached.FetchedAtMs).UTC()
	var out []agent.Limit
	for _, w := range cacheWindows {
		var x usageCacheWindow
		if json.Unmarshal(f.Cached.Utilization[w.name], &x) != nil || x.Utilization == nil {
			continue
		}
		reset, err := time.Parse(time.RFC3339, x.ResetsAt)
		if err != nil {
			continue
		}
		out = append(out, agent.Limit{Window: w.name, UsedPercent: *x.Utilization, WindowMinutes: w.minutes,
			ResetsAt: reset.UTC(), ObservedAt: observed})
	}
	return out
}
