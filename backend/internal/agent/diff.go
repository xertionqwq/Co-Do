package agent

import (
	"bytes"
	"strings"
	"unicode/utf8"

	"github.com/xertionqwq/co-do/backend/internal/filesvc"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

type DiffLine struct {
	Type    string `json:"type"`
	OldLine int    `json:"oldLine"`
	NewLine int    `json:"newLine"`
	Text    string `json:"text"`
}

type DiffHunk struct {
	OldStart int        `json:"oldStart"`
	OldLines int        `json:"oldLines"`
	NewStart int        `json:"newStart"`
	NewLines int        `json:"newLines"`
	Lines    []DiffLine `json:"lines"`
}

type ChangesetDiff struct {
	ChangesetID       string                     `json:"changesetId"`
	ChangesetRevision int                        `json:"changesetRevision"`
	ChangesetStatus   string                     `json:"changesetStatus"`
	Item              storage.AgentChangesetItem `json:"item"`
	IsBinary          bool                       `json:"isBinary"`
	Truncated         bool                       `json:"truncated"`
	TruncatedReason   string                     `json:"truncatedReason,omitempty"`
	AddedLines        int                        `json:"addedLines"`
	DeletedLines      int                        `json:"deletedLines"`
	Hunks             []DiffHunk                 `json:"hunks"`
}

func (d *ChangesetDiff) truncate(reason string) {
	d.Truncated, d.TruncatedReason = true, reason
}

func (s *Service) itemDiff(i storage.AgentChangesetItem, hunks bool) ChangesetDiff {
	d := ChangesetDiff{Item: i, Hunks: []DiffHunk{}}
	if i.BaseSizeBytes > filesvc.MaxAgentTextBytes || i.DraftSizeBytes > filesvc.MaxAgentTextBytes {
		d.truncate("单侧文本超过 256 KiB")
		return d
	}
	var bodies [2][]byte
	for n, digest := range []string{i.BaseSHA256, i.DraftSHA256} {
		if digest == "" {
			continue
		}
		size := i.BaseSizeBytes
		if n == 1 {
			size = i.DraftSizeBytes
		}
		data, err := s.files.AgentSnapshot(digest, size)
		if err != nil {
			d.truncate("快照不可用")
			return d
		}
		if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
			d.IsBinary = true
			return d
		}
		bodies[n] = data
	}
	d.compare(string(bodies[0]), string(bodies[1]), hunks)
	d.Item.AddedLines, d.Item.DeletedLines = d.AddedLines, d.DeletedLines
	return d
}

// 比较时保留行尾，避免把末行换行符变化吞掉。先把行映射为整数，使每个状态只做常数次比较。
func (d *ChangesetDiff) compare(old, next string, hunks bool) {
	const maxLines, maxSteps = 4000, 2_000_000
	if max(len(old), len(next)) > filesvc.MaxAgentTextBytes {
		d.truncate("单侧文本超过 256 KiB")
		return
	}
	ids := make(map[string]int)
	text := []string{""}
	split := func(body string) []int {
		var lines []int
		for raw := range strings.Lines(body) {
			id := ids[raw]
			if id == 0 {
				id = len(text)
				text = append(text, strings.TrimSuffix(strings.TrimSuffix(raw, "\n"), "\r"))
				ids[raw] = id
			}
			lines = append(lines, id)
			if len(lines) > maxLines {
				break
			}
		}
		return lines
	}
	a, b := split(old), split(next)
	m, n := len(a), len(b)
	if m > maxLines || n > maxLines {
		d.truncate("单侧文本超过 4000 行")
		return
	}
	if m*n > maxSteps {
		d.truncate("差异计算超过 200 万步")
		return
	}
	// 摘要只需要最长公共子序列长度，复用两行。展开时保留整表以便回溯。
	width := n+1
	height := 2
	if hunks {
		height = m+1
	}
	dp := make([]uint16, height*width)
	for x := m-1; x >= 0; x-- {
		row, below := x%height*width, (x+1)%height*width
		for y := n-1; y >= 0; y-- {
			if a[x] == b[y] {
				dp[row+y] = 1 + dp[below+y+1]
			} else {
				dp[row+y] = max(dp[below+y], dp[row+y+1])
			}
		}
	}
	d.AddedLines, d.DeletedLines = n-int(dp[0]), m-int(dp[0])
	if !hunks {
		return
	}
	var lines []DiffLine
	for x, y := 0, 0; x < m || y < n; {
		switch {
		case x < m && y < n && a[x] == b[y]:
			lines = append(lines, DiffLine{"context", x+1, y+1, text[a[x]]})
			x++
			y++
		case y == n || (x < m && dp[(x+1)*width+y] >= dp[x*width+y+1]):
			lines = append(lines, DiffLine{"del", x+1, 0, text[a[x]]})
			x++
		default:
			lines = append(lines, DiffLine{"add", 0, y+1, text[b[y]]})
			y++
		}
	}
	d.Hunks = groupHunks(lines)
}

// 合并上下文相接或重叠的区间。纯新增/删除时，空侧起点采用统一 Diff 的前一行编号。
func groupHunks(lines []DiffLine) []DiffHunk {
	var hunks []DiffHunk
	old, next, cursor := 0, 0, 0
	for n, line := range lines {
		if line.Type == "context" {
			continue
		}
		start, end := max(0, n-3), min(len(lines), n+4)
		if len(hunks) == 0 || start > cursor {
			// 两段之间被省略的行全部是 context。
			old, next = old+start-cursor, next+start-cursor
			cursor = start
			hunks = append(hunks, DiffHunk{OldStart: old, NewStart: next})
		}
		h := &hunks[len(hunks)-1]
		for ; cursor < end; cursor++ {
			l := lines[cursor]
			h.Lines = append(h.Lines, l)
			if l.OldLine != 0 {
				old++
				h.OldLines++
			}
			if l.NewLine != 0 {
				next++
				h.NewLines++
			}
		}
	}
	for n := range hunks {
		if hunks[n].OldLines > 0 {
			hunks[n].OldStart++
		}
		if hunks[n].NewLines > 0 {
			hunks[n].NewStart++
		}
	}
	return hunks
}
