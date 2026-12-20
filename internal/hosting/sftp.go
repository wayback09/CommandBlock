package hosting

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/workspace"
)

type sftpFS interface {
	Stat(p string) (os.FileInfo, error)
	Open(p string) (io.ReadCloser, error)
	Create(p string) (io.WriteCloser, error)
	MkdirAll(p string) error
	Rename(oldp, newp string) error
	Remove(p string) error
	Close() error
}

type sftpConfig struct {
	Host          string
	Port          int
	User          string
	Password      string
	PrivateKey    []byte
	Passphrase    string
	KnownHostsPath string
}

type sftpSession struct {
	client *sftp.Client
	ssh    *ssh.Client
}

func (s *sftpSession) Stat(p string) (os.FileInfo, error) { return s.client.Stat(p) }
func (s *sftpSession) Open(p string) (io.ReadCloser, error) { return s.client.Open(p) }
func (s *sftpSession) Create(p string) (io.WriteCloser, error) { return s.client.Create(p) }
func (s *sftpSession) MkdirAll(p string) error { return s.client.MkdirAll(p) }
func (s *sftpSession) Rename(oldp, newp string) error { return s.client.Rename(oldp, newp) }
func (s *sftpSession) Remove(p string) error { return s.client.Remove(p) }

func (s *sftpSession) Close() error {
	err1 := s.client.Close()
	err2 := s.ssh.Close()
	if err1 != nil {
		return err1
	}
	return err2
}

func tofuHostKeyCallback(knownHostsPath string) (ssh.HostKeyCallback, error) {
	if knownHostsPath == "" {
		knownHostsPath = filepath.Join(os.TempDir(), "commandblock-known-hosts")
	}
	if err := os.MkdirAll(filepath.Dir(knownHostsPath), 0o700); err != nil {
		return nil, err
	}
	if _, err := os.Stat(knownHostsPath); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(knownHostsPath, nil, 0o600); err != nil {
			return nil, err
		}
	}
	cb, err := knownhosts.New(knownHostsPath)
	if err != nil {
		return nil, err
	}
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		err := cb(hostname, remote, key)
		if err == nil {
			return nil
		}
		var ke *knownhosts.KeyError
		if errors.As(err, &ke) && len(ke.Want) == 0 {
			f, ferr := os.OpenFile(knownHostsPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if ferr != nil {
				return ferr
			}
			_, werr := f.WriteString(knownhosts.Line([]string{knownhosts.Normalize(hostname)}, key) + "\n")
			cerr := f.Close()
			if werr != nil {
				return werr
			}
			return cerr
		}
		if errors.As(err, &ke) && len(ke.Want) > 0 {
			return fmt.Errorf("server SSH host key changed; refusing to connect (expected %s)", ke.Want[0].Key.Type())
		}
		return err
	}, nil
}

func dialSFTP(cfg sftpConfig) (sftpFS, func() error, error) {
	cb, err := tofuHostKeyCallback(cfg.KnownHostsPath)
	if err != nil {
		return nil, nil, err
	}
	var auth []ssh.AuthMethod
	if len(cfg.PrivateKey) > 0 {
		var signer ssh.Signer
		if cfg.Passphrase != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase(cfg.PrivateKey, []byte(cfg.Passphrase))
		} else {
			signer, err = ssh.ParsePrivateKey(cfg.PrivateKey)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("parse SFTP private key: %w", err)
		}
		auth = append(auth, ssh.PublicKeys(signer))
	}
	if cfg.Password != "" {
		auth = append(auth, ssh.Password(cfg.Password))
	}
	if len(auth) == 0 {
		return nil, nil, errors.New("no SFTP password or private key provided")
	}
	port := cfg.Port
	if port == 0 {
		port = 22
	}
	sshClient, err := ssh.Dial("tcp", net.JoinHostPort(cfg.Host, strconv.Itoa(port)), &ssh.ClientConfig{
		User:            cfg.User,
		Auth:            auth,
		HostKeyCallback: cb,
		Timeout:         20 * time.Second,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("connect SFTP %s: %w", net.JoinHostPort(cfg.Host, strconv.Itoa(port)), err)
	}
	client, err := sftp.NewClient(sshClient)
	if err != nil {
		sshClient.Close()
		return nil, nil, fmt.Errorf("start SFTP session: %w", err)
	}
	sess := &sftpSession{client: client, ssh: sshClient}
	return sess, sess.Close, nil
}

type SFTP struct {
	cfg     sftpConfig
	root    string
	open    func(sftpConfig) (sftpFS, func() error, error)
	fs      sftpFS
	closeFn func() error
}

func NewSFTP(cfg sftpConfig, root, knownHostsPath string) *SFTP {
	cfg.KnownHostsPath = knownHostsPath
	return &SFTP{
		cfg:  cfg,
		root: root,
		open: dialSFTP,
	}
}

func newSFTPForTest(fs sftpFS, root string, closeFn func() error) *SFTP {
	return &SFTP{
		root:    root,
		fs:      fs,
		closeFn: closeFn,
	}
}

func (s *SFTP) Kind() model.HostKind { return model.HostSFTP }

func (s *SFTP) Capabilities() Capabilities {
	return Capabilities{List: true, Write: true, Delete: true, Backup: true}
}

func (s *SFTP) connect() error {
	if s.fs != nil {
		return nil
	}
	if s.open == nil {
		return errors.New("SFTP connection is not configured")
	}
	fsys, closeFn, err := s.open(s.cfg)
	if err != nil {
		return err
	}
	s.fs = fsys
	s.closeFn = closeFn
	return nil
}

func (s *SFTP) remoteRoot() string {
	root := strings.TrimSpace(filepath.ToSlash(s.root))
	if root == "" || root == "." {
		return "."
	}
	return root
}

func (s *SFTP) remotePath(rel string) (string, error) {
	clean, err := workspace.CleanRel(rel)
	if err != nil {
		return "", err
	}
	root := s.remoteRoot()
	if root == "." {
		return clean, nil
	}
	if root == "/" {
		return path.Join("/", clean), nil
	}
	return path.Join(root, clean), nil
}

func (s *SFTP) Test(ctx context.Context) error {
	if err := s.connect(); err != nil {
		return err
	}
	info, err := s.fs.Stat(s.remoteRoot())
	if err != nil {
		return fmt.Errorf("SFTP folder %q not found: %w", s.remoteRoot(), err)
	}
	if !info.IsDir() {
		return fmt.Errorf("SFTP path %q is not a folder", s.remoteRoot())
	}
	return nil
}

func (s *SFTP) Snapshot(ctx context.Context, paths []string) (map[string]RemoteFile, error) {
	if err := s.connect(); err != nil {
		return nil, err
	}
	out := map[string]RemoteFile{}
	for _, rel := range paths {
		clean, err := workspace.CleanRel(rel)
		if err != nil {
			return nil, err
		}
		rp, err := s.remotePath(clean)
		if err != nil {
			return nil, err
		}
		info, err := s.fs.Stat(rp)
		if err != nil {
			if sftpNotExist(err) {
				continue
			}
			return nil, err
		}
		if info.IsDir() {
			continue
		}
		out[clean] = RemoteFile{Path: clean, Size: info.Size(), ModTime: info.ModTime()}
	}
	return out, nil
}

func sftpNotExist(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, fs.ErrNotExist) || os.IsNotExist(err) {
		return true
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "no such file") || strings.Contains(s, "does not exist")
}

func (s *SFTP) Download(ctx context.Context, rel string, w io.Writer) error {
	if err := s.connect(); err != nil {
		return err
	}
	rp, err := s.remotePath(rel)
	if err != nil {
		return err
	}
	f, err := s.fs.Open(rp)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(w, f)
	return err
}

func (s *SFTP) Deploy(ctx context.Context, b Bundle, progress func(Progress)) error {
	if progress == nil {
		progress = func(Progress) {}
	}
	if err := s.connect(); err != nil {
		return err
	}
	if b.WorkspaceDir == "" {
		return errors.New("deploy bundle has no workspace folder")
	}
	var done int64
	total := b.TotalBytes
	for _, rel := range b.Update {
		clean, err := workspace.CleanRel(rel)
		if err != nil {
			return err
		}
		local, err := workspace.SafeJoin(b.WorkspaceDir, clean)
		if err != nil {
			return err
		}
		if _, err := os.Stat(local); err != nil {
			return err
		}
		rp, err := s.remotePath(clean)
		if err != nil {
			return err
		}
		dir := path.Dir(rp)
		if dir != "." && dir != "/" {
			if err := s.fs.MkdirAll(dir); err != nil {
				return fmt.Errorf("create remote folder %s: %w", dir, err)
			}
		}
		progress(Progress{Stage: "upload", Message: clean, Done: done, Total: total})
		in, err := os.Open(local)
		if err != nil {
			return err
		}
		tmp := fmt.Sprintf("%s.sb-tmp-%d", rp, time.Now().UnixNano())
		out, err := s.fs.Create(tmp)
		if err != nil {
			in.Close()
			return fmt.Errorf("create remote file %s: %w", rp, err)
		}
		n, copyErr := io.Copy(out, in)
		in.Close()
		closeErr := out.Close()
		if copyErr != nil {
			_ = s.fs.Remove(tmp)
			return copyErr
		}
		if closeErr != nil {
			_ = s.fs.Remove(tmp)
			return closeErr
		}
		if err := s.fs.Rename(tmp, rp); err != nil {
			if rerr := s.fs.Remove(rp); rerr == nil || sftpNotExist(rerr) {
				if err2 := s.fs.Rename(tmp, rp); err2 == nil {
					err = nil
				}
			}
			if err != nil {
				_ = s.fs.Remove(tmp)
				return fmt.Errorf("replace remote file %s: %w", rp, err)
			}
		}
		done += n
		progress(Progress{Stage: "upload", Message: clean, Done: done, Total: total})
	}
	for _, rel := range b.Deletes {
		clean, err := workspace.CleanRel(rel)
		if err != nil {
			return err
		}
		rp, err := s.remotePath(clean)
		if err != nil {
			return err
		}
		if err := s.fs.Remove(rp); err != nil && !sftpNotExist(err) {
			return fmt.Errorf("delete remote file %s: %w", rp, err)
		}
	}
	return nil
}

func (s *SFTP) Power(ctx context.Context, action PowerAction) error { return ErrUnsupported }
func (s *SFTP) WaitReady(ctx context.Context, timeout time.Duration, progress func(Progress)) (LogReport, error) {
	return LogReport{}, ErrUnsupported
}

func (s *SFTP) Close() error {
	if s.closeFn != nil {
		err := s.closeFn()
		s.fs = nil
		s.closeFn = nil
		return err
	}
	return nil
}
