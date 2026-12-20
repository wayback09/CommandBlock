package hosting

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/workspace"
)

type Manual struct {
	target    model.HostTarget
	exportDir string
}

func NewManual(target model.HostTarget, exportDir string) *Manual {
	if exportDir == "" {
		exportDir = target.ExportDir
	}
	return &Manual{target: target, exportDir: exportDir}
}

func (m *Manual) Kind() model.HostKind        { return model.HostManual }
func (m *Manual) Capabilities() Capabilities { return Capabilities{} }
func (m *Manual) Test(ctx context.Context) error {
	if m.exportDir == "" {
		return fmt.Errorf("choose a folder for update packages")
	}
	return os.MkdirAll(m.exportDir, 0o755)
}
func (m *Manual) Snapshot(ctx context.Context, paths []string) (map[string]RemoteFile, error) {
	return map[string]RemoteFile{}, nil
}
func (m *Manual) Download(ctx context.Context, path string, w io.Writer) error {
	return ErrUnsupported
}
func (m *Manual) Deploy(ctx context.Context, b Bundle, progress func(Progress)) error {
	if b.ZipPath == "" {
		return ErrUnsupported
	}
	if progress == nil {
		progress = func(Progress) {}
	}
	if m.exportDir == "" {
		return fmt.Errorf("choose a folder for update packages")
	}
	if err := os.MkdirAll(m.exportDir, 0o755); err != nil {
		return err
	}
	name := b.Name
	if name == "" {
		name = fmt.Sprintf("commandblock-update-%d.zip", time.Now().Unix())
	}
	dst := filepath.Join(m.exportDir, filepath.Base(name))
	progress(Progress{Stage: "package", Message: "Creating update package " + filepath.Base(dst)})
	if err := workspace.CopyFile(b.ZipPath, dst, 0o644); err != nil {
		return err
	}
	if b.TotalBytes > 0 {
		progress(Progress{Stage: "package", Message: "Update package ready", Done: b.TotalBytes, Total: b.TotalBytes})
	}
	return nil
}
func (m *Manual) Power(ctx context.Context, action PowerAction) error { return ErrUnsupported }
func (m *Manual) WaitReady(ctx context.Context, timeout time.Duration, progress func(Progress)) (LogReport, error) {
	return LogReport{}, ErrUnsupported
}
func (m *Manual) Close() error { return nil }

func (m *Manual) ExportDir() string { return m.exportDir }
