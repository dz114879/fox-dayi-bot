package schedule

import "encoding/json"

// Guilds snapshots the active gateway guilds for a single scheduler query.
// A nil callback is for offline use. An installed but empty callback permits
// no work, including while a new READY inventory is being checked.
type Guilds func() []string

func (g Guilds) JSON() any {
	if g == nil {
		return nil
	}
	b, _ := json.Marshal(g()) // IDs are strings, matching the SQLite TEXT columns.
	return string(b)
}

const ActiveGuild = " AND (?1 IS NULL OR guild IN (SELECT value FROM json_each(?1))) "
