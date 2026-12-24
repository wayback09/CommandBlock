// Package applog writes everything the app does to a log file on this computer.
// Known secrets and URL query strings are removed before anything is written.
package applog

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	fileName = "commandblock.log"
	keepOld  = 3    // commandblock.log.1 … .3
	maxValue = 2000 // characters kept of one value
)

var (
	maxSize int64 = 5 << 20 // per file

	mu      sync.Mutex
	file    *os.File
	size    int64
	path    string
	secrets = map[string]bool{}
	last    = map[string]string{}
)

// Init starts logging into dir. Until it is called, logging does nothing.
func Init(dir string) error {
	mu.Lock()
	defer mu.Unlock()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if file != nil {
		file.Close()
	}
	path = filepath.Join(dir, fileName)
	if err := open(); err != nil {
		return err
	}
	// If the app itself crashes, Go writes the reason here.
	if crash, err := os.OpenFile(filepath.Join(dir, "crash.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		_ = debug.SetCrashOutput(crash, debug.CrashOptions{})
		crash.Close()
	}
	return nil
}

// Close stops logging.
func Close() {
	mu.Lock()
	defer mu.Unlock()
	_ = debug.SetCrashOutput(nil, debug.CrashOptions{}) // lets go of crash.log
	if file != nil {
		file.Close()
		file = nil
	}
}

// Path returns the current log file, or "" when logging is off.
func Path() string {
	mu.Lock()
	defer mu.Unlock()
	return path
}

func open() error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		file = nil
		return err
	}
	file, size = f, 0
	if info, err := f.Stat(); err == nil {
		size = info.Size()
	}
	return nil
}

func rotate() {
	file.Close()
	for i := keepOld - 1; i >= 1; i-- {
		_ = os.Rename(path+"."+strconv.Itoa(i), path+"."+strconv.Itoa(i+1))
	}
	_ = os.Rename(path, path+".1")
	_ = open()
}

// Secret makes sure value never appears in the log.
func Secret(value string) {
	value = strings.TrimSpace(value)
	if len(value) < 4 {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	secrets[value] = true
}

var (
	urlQuery  = regexp.MustCompile(`(https?://[^\s"'?]+)\?[^\s"']*`)
	urlUser   = regexp.MustCompile(`(https?://)[^\s/"'@]+@`)
	keyShapes = regexp.MustCompile(`(?i)\bbearer\s+[^\s"']+|\b(?:sk-|gsk_|csk-|AIza)[A-Za-z0-9_\-]{8,}`)
)

func clean(s string) string {
	for v := range secrets {
		s = strings.ReplaceAll(s, v, "[hidden]")
	}
	s = urlQuery.ReplaceAllString(s, "$1?…")
	s = urlUser.ReplaceAllString(s, "$1")
	s = keyShapes.ReplaceAllString(s, "[hidden]")
	if len(s) > maxValue {
		s = fmt.Sprintf("%s… (%d more bytes)", strings.ToValidUTF8(s[:maxValue], ""), len(s)-maxValue)
	}
	return s
}

func write(level, area, msg string, kv []any) {
	mu.Lock()
	defer mu.Unlock()
	if file == nil {
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %-5s %-7s %s", time.Now().Format("2006-01-02 15:04:05.000"), level, area, oneLine(clean(msg)))
	for i := 0; i+1 < len(kv); i += 2 {
		v := kv[i+1]
		if d, ok := v.(time.Duration); ok {
			v = d.Round(time.Millisecond)
		}
		s := clean(fmt.Sprint(v))
		if s == "" || strings.ContainsAny(s, " \t\r\n\"=") {
			s = quote(s)
		}
		fmt.Fprintf(&b, " %v=%s", kv[i], s)
	}
	b.WriteByte('\n')
	n, _ := file.WriteString(b.String())
	if size += int64(n); size > maxSize {
		rotate()
	}
}

func oneLine(s string) string { return strings.NewReplacer("\r", "", "\n", `\n`).Replace(s) }

func quote(s string) string { return `"` + strings.ReplaceAll(oneLine(s), `"`, `\"`) + `"` }

// Info records something that happened. kv are name, value pairs.
func Info(area, msg string, kv ...any) { write("INFO", area, msg, kv) }

// Error records something that went wrong.
func Error(area, msg string, kv ...any) { write("ERROR", area, msg, kv) }

// Result records an action's outcome as an error if err is set.
func Result(area, msg string, err error, kv ...any) {
	if err != nil {
		write("ERROR", area, msg, append(kv, "error", err))
		return
	}
	write("INFO", area, msg, kv)
}

// Status records a progress text, skipping repeats such as download ticks.
func Status(area, msg string) {
	mu.Lock()
	same := msg == "" || last[area] == msg
	last[area] = msg
	mu.Unlock()
	if !same {
		write("INFO", area, msg, nil)
	}
}
