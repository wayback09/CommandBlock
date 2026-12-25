package history

import (
	"path"
	"sort"
	"strings"
)

// Line is one line of a comparison. Op is '+', '-', ' ' or '…' for a gap.
type Line struct {
	Op   rune
	Text string
}

// lines splits a file for comparing. In .properties files neither the comments
// nor the order matter, and Minecraft changes both.
func lines(rel string, data []byte) []string {
	text := strings.TrimRight(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if text == "" {
		return nil
	}
	out := strings.Split(text, "\n")
	if path.Ext(rel) != ".properties" {
		return out
	}
	kept := out[:0]
	for _, l := range out {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			kept = append(kept, l)
		}
	}
	sort.Strings(kept)
	return kept
}

// Diff compares the text of a changed file, or returns nil for a jar.
func (l *Log) Diff(c Change) []Line {
	if c.Kind == "jar" {
		return nil
	}
	read := func(sum string) []string {
		if sum == "" {
			return nil
		}
		data, err := l.get(sum)
		if err != nil {
			return []string{"(" + err.Error() + ")"}
		}
		return lines(c.Path, data)
	}
	return compare(read(c.Old), read(c.New), 2)
}

// compare finds the shortest list of removed and added lines, with some lines
// around them.
func compare(a, b []string, around int) []Line {
	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		start++
	}
	end := 0
	for end < len(a)-start && end < len(b)-start && a[len(a)-1-end] == b[len(b)-1-end] {
		end++
	}
	all := make([]Line, 0, len(a)+len(b))
	for _, t := range a[:start] {
		all = append(all, Line{' ', t})
	}
	x, y := a[start:len(a)-end], b[start:len(b)-end]
	if len(x)*len(y) > 4_000_000 { // would take too much memory: show it as replaced
		for _, t := range x {
			all = append(all, Line{'-', t})
		}
		for _, t := range y {
			all = append(all, Line{'+', t})
		}
	} else {
		// common[i][j] is how many lines x[i:] and y[j:] have in common.
		common := make([][]int32, len(x)+1)
		for i := range common {
			common[i] = make([]int32, len(y)+1)
		}
		for i := len(x) - 1; i >= 0; i-- {
			for j := len(y) - 1; j >= 0; j-- {
				if x[i] == y[j] {
					common[i][j] = common[i+1][j+1] + 1
				} else {
					common[i][j] = max(common[i+1][j], common[i][j+1])
				}
			}
		}
		i, j := 0, 0
		for i < len(x) || j < len(y) {
			switch {
			case i < len(x) && j < len(y) && x[i] == y[j]:
				all = append(all, Line{' ', x[i]})
				i, j = i+1, j+1
			case j == len(y) || i < len(x) && common[i+1][j] >= common[i][j+1]:
				all = append(all, Line{'-', x[i]})
				i++
			default:
				all = append(all, Line{'+', y[j]})
				j++
			}
		}
	}
	for _, t := range a[len(a)-end:] {
		all = append(all, Line{' ', t})
	}

	// Leave out the lines far from any change.
	near := make([]bool, len(all))
	for i, l := range all {
		if l.Op != ' ' {
			for k := max(0, i-around); k <= min(len(all)-1, i+around); k++ {
				near[k] = true
			}
		}
	}
	var out []Line
	for i, l := range all {
		if near[i] {
			out = append(out, l)
		} else if len(out) > 0 && out[len(out)-1].Op != '…' {
			out = append(out, Line{'…', ""})
		}
	}
	if n := len(out); n > 0 && out[n-1].Op == '…' {
		out = out[:n-1]
	}
	return out
}

// Text writes a comparison the way the AI reads it, at most about limit bytes.
func (l *Log) Text(changes []Change, limit int) string {
	var b strings.Builder
	for _, c := range changes {
		if b.Len() > limit {
			b.WriteString("[more files changed]\n")
			break
		}
		b.WriteString(c.How + " " + c.Path + "\n")
		if c.Kind == "source" && c.How != "changed" {
			continue
		}
		for _, line := range l.Diff(c) {
			if b.Len() > limit {
				b.WriteString("[cut]\n")
				break
			}
			text := line.Text
			if len(text) > 400 {
				text = strings.ToValidUTF8(text[:400], "") + "…"
			}
			b.WriteString(string(line.Op) + " " + text + "\n")
		}
	}
	return b.String()
}
