package hosting

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/netx"
)

var ErrUnsupported = errors.New("this host connection does not support that operation")

type Capabilities struct {
	List    bool
	Write   bool
	Delete  bool
	Power   bool
	Restart bool
	Logs    bool
	Backup  bool
}

type RemoteFile struct {
	Path    string    `json:"path"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time,omitempty"`
	SHA256  string    `json:"sha256,omitempty"`
}

type Bundle struct {
	Name         string
	WorkspaceDir string
	ZipPath      string
	Update       []string
	Deletes      []string
	TotalBytes   int64
}

type Progress struct {
	Stage   string `json:"stage"`
	Message string `json:"message"`
	Done    int64  `json:"done,omitempty"`
	Total   int64  `json:"total,omitempty"`
}

type LogReport struct {
	Ready    bool     `json:"ready"`
	TimedOut bool     `json:"timed_out"`
	Errors   []string `json:"errors,omitempty"`
	Lines    []string `json:"lines,omitempty"`
	ExitCode *int     `json:"exit_code,omitempty"`
}

type PowerAction string

const (
	PowerStop    PowerAction = "stop"
	PowerStart   PowerAction = "start"
	PowerRestart PowerAction = "restart"
)

type Adapter interface {
	Kind() model.HostKind
	Capabilities() Capabilities
	Test(ctx context.Context) error
	Snapshot(ctx context.Context, paths []string) (map[string]RemoteFile, error)
	Download(ctx context.Context, path string, w io.Writer) error
	Deploy(ctx context.Context, b Bundle, progress func(Progress)) error
	Power(ctx context.Context, action PowerAction) error
	WaitReady(ctx context.Context, timeout time.Duration, progress func(Progress)) (LogReport, error)
	Close() error
}

type AdapterOptions struct {
	HTTPClient        *http.Client
	KnownHostsPath    string
	ExportDirFallback string
	ReadyTimeout      time.Duration
}

func NewAdapter(target model.HostTarget, sec Secrets, opts AdapterOptions) (Adapter, error) {
	client := opts.HTTPClient
	if client == nil {
		client = netx.Client(0)
	}
	switch target.Kind {
	case model.HostCalagopus:
		if strings.TrimSpace(target.PanelURL) == "" {
			return nil, errors.New("Calagopus panel address is missing")
		}
		if strings.TrimSpace(target.ServerID) == "" {
			return nil, errors.New("Calagopus server UUID is missing")
		}
		key, err := sec.Get(SecretKey(target.ID, FieldAPIKey))
		if err != nil {
			if errors.Is(err, ErrSecretNotFound) {
				return nil, errors.New("Calagopus API key is not saved for this host")
			}
			return nil, fmt.Errorf("read Calagopus API key: %w", err)
		}
		if strings.TrimSpace(key) == "" {
			return nil, errors.New("Calagopus API key is empty")
		}
		c := NewCalagopus(target.PanelURL, target.ServerID, key, client)
		c.ReadyTimeout = opts.ReadyTimeout
		return c, nil
	case model.HostSFTP:
		if strings.TrimSpace(target.SFTPHost) == "" || strings.TrimSpace(target.SFTPUser) == "" {
			return nil, errors.New("SFTP host and username are required")
		}
		password, _ := sec.Get(SecretKey(target.ID, FieldSFTPPassword))
		passphrase, _ := sec.Get(SecretKey(target.ID, FieldSFTPPassphrase))
		key, err := readPrivateKey(target.PrivateKeyPath)
		if err != nil && target.PrivateKeyPath != "" {
			return nil, fmt.Errorf("read private key: %w", err)
		}
		if password == "" && len(key) == 0 {
			return nil, errors.New("enter an SFTP password or choose a private key")
		}
		port := target.SFTPPort
		if port == 0 {
			port = 22
		}
		cfg := sftpConfig{
			Host:       target.SFTPHost,
			Port:       port,
			User:       target.SFTPUser,
			Password:   password,
			PrivateKey: key,
			Passphrase: passphrase,
		}
		return NewSFTP(cfg, target.SFTPRoot, opts.KnownHostsPath), nil
	case model.HostManual:
		exportDir := target.ExportDir
		if exportDir == "" {
			exportDir = opts.ExportDirFallback
		}
		return NewManual(target, exportDir), nil
	}
	return nil, fmt.Errorf("unsupported host kind %q", target.Kind)
}

func readPrivateKey(path string) ([]byte, error) {
	if path == "" {
		return nil, nil
	}
	return os.ReadFile(path)
}

func logIsReadyLine(line string) bool {
	return strings.Contains(line, "Done (") && (strings.Contains(line, "For help") || strings.Contains(line, "help"))
}

func logIsErrorLine(line string) bool {
	upper := strings.ToUpper(line)
	return strings.Contains(upper, "ERROR") || strings.Contains(upper, "EXCEPTION") ||
		strings.Contains(upper, "CAUSED BY:") || strings.Contains(upper, "COULD NOT LOAD") ||
		strings.Contains(upper, "FAILED TO START") || strings.Contains(upper, "UNSUPPORTEDCLASSVERSIONERROR")
}

func lastNonEmptyLines(lines []string, n int) []string {
	var out []string
	for i := len(lines) - 1; i >= 0 && len(out) < n; i-- {
		l := strings.TrimRight(lines[i], "\r")
		if strings.TrimSpace(l) == "" {
			continue
		}
		out = append(out, l)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func headLines(lines []string, n int) []string {
	if n > len(lines) {
		n = len(lines)
	}
	return lines[:n]
}
