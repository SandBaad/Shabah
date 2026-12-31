package reachobserver

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Fourteen rotating UTC day slots. No identity fields or inferred labels.
type Candidate struct {
	Minute int64  `json:"minute"`
	X      [2]int `json:"x"`
}

func appendCandidate(dir string, r Report) error {
	day := r.Minute / 1440
	path := filepath.Join(dir, fmt.Sprintf("counts-%02d.json", day%14))
	var rows []Candidate
	if stat, e := os.Lstat(path); e == nil {
		if !stat.Mode().IsRegular() || stat.Size() > 128<<10 {
			return incompatible
		}
		b, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		if json.Unmarshal(b, &rows) != nil || len(rows) > 1440 {
			return incompatible
		}
		if len(rows) > 0 {
			last := rows[len(rows)-1].Minute
			if last >= r.Minute {
				return nil
			}
			if last/1440 != day {
				rows = nil
			}
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	if len(rows) >= 1440 {
		return incompatible
	}
	return save(path, append(rows, Candidate{r.Minute, [2]int{*r.Flows, *r.Rejections}}))
}
