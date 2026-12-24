package deploy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"dev.servebuilder.app/internal/hosting"
	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/workspace"
)

const (
	PhasePrepared = "prepared"
	PhaseStopped  = "stopped"
	PhaseUploaded = "uploaded"
	PhaseStarted  = "started"
	PhaseAwaiting = "awaiting_confirmation"
	PhaseDone     = "done"
)

var ErrAwaitingConfirmation = errors.New("the previous sync is waiting for you to confirm that the server restarted")

type State struct {
	TargetID   string           `json:"target_id"`
	Target     model.HostTarget `json:"target"`
	Deployed   model.Manifest   `json:"deployed"`
	Revision   int              `json:"revision"`
	History    []model.Revision `json:"history"`
	LastStatus string           `json:"last_status,omitempty"`
}

type Journal struct {
	TargetID     string         `json:"target_id"`
	Revision     int            `json:"revision"`
	StartedAt    time.Time      `json:"started_at"`
	Phase        string         `json:"phase"`
	Adapter      model.HostKind `json:"adapter"`
	Previous     model.Manifest `json:"previous"`
	New          model.Manifest `json:"new"`
	Diff         model.Diff     `json:"diff"`
	BeforeDir    string         `json:"before_dir,omitempty"`
	BeforeZip    string         `json:"before_zip,omitempty"`
	BeforeFiles  []string       `json:"before_files,omitempty"`
	CreatedPaths []string       `json:"created_paths,omitempty"`
	BundleZip    string         `json:"bundle_zip,omitempty"`
	NewDir       string         `json:"new_dir,omitempty"`
	Message      string         `json:"message,omitempty"`
}

type Manager struct {
	Store *workspace.Store
}

func NewManager(store *workspace.Store) *Manager {
	return &Manager{Store: store}
}

func hostsRel(targetID string) string { return path.Join("hosts", targetID+".json") }
func deployRel(targetID, name string) string {
	return path.Join("deploy", targetID, name)
}

func (m *Manager) SaveTarget(projectID string, target model.HostTarget) error {
	if target.ID == "" {
		return errors.New("host target has no id")
	}
	return m.Store.WriteStateJSON(projectID, hostsRel(target.ID), target)
}

func (m *Manager) ListTargets(projectID string) ([]model.HostTarget, error) {
	dir, err := workspace.SafeJoin(m.Store.StateDir(projectID), "hosts")
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return []model.HostTarget{}, nil
	}
	if err != nil {
		return nil, err
	}
	var out []model.HostTarget
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		var t model.HostTarget
		err := m.Store.ReadStateJSON(projectID, hostsRel(id), &t)
		if err == nil {
			out = append(out, t)
		}
	}
	return out, nil
}

func (m *Manager) LoadState(projectID, targetID string) (*State, error) {
	var st State
	err := m.Store.ReadStateJSON(projectID, deployRel(targetID, "state.json"), &st)
	if errors.Is(err, os.ErrNotExist) {
		return &State{TargetID: targetID, Deployed: model.Manifest{}, History: []model.Revision{}}, nil
	}
	if err != nil {
		return nil, err
	}
	if st.Deployed == nil {
		st.Deployed = model.Manifest{}
	}
	if st.TargetID == "" {
		st.TargetID = targetID
	}
	return &st, nil
}

func (m *Manager) SaveState(projectID string, st *State) error {
	return m.Store.WriteStateJSON(projectID, deployRel(st.TargetID, "state.json"), st)
}

func (m *Manager) LoadJournal(projectID, targetID string) (*Journal, error) {
	var j Journal
	err := m.Store.ReadStateJSON(projectID, deployRel(targetID, "journal.json"), &j)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}

func (m *Manager) saveJournal(projectID string, j *Journal) error {
	return m.Store.WriteStateJSON(projectID, deployRel(j.TargetID, "journal.json"), j)
}

func (m *Manager) clearJournal(projectID, targetID string) error {
	return m.Store.DeleteState(projectID, deployRel(targetID, "journal.json"))
}

func (m *Manager) absState(projectID, rel string) (string, error) {
	return workspace.SafeJoin(m.Store.StateDir(projectID), rel)
}

type Drift struct {
	Path       string `json:"path"`
	LocalSize  int64  `json:"local_size"`
	RemoteSize int64  `json:"remote_size"`
}

type DriftError struct {
	Drift []Drift
}

func (e *DriftError) Error() string {
	return fmt.Sprintf("%d server files were changed outside CommandBlock", len(e.Drift))
}

type SyncOptions struct {
	Emit         func(hosting.Progress)
	ConfirmDrift func(ctx context.Context, drift []Drift) (bool, error)
	ReadyTimeout time.Duration
}

type SyncResult struct {
	Revision          model.Revision `json:"revision"`
	RevisionID        int            `json:"revision_id"`
	NeedsConfirmation bool           `json:"needs_confirmation"`
	ManualHost        bool           `json:"manual_host"`
	ManualZip         string         `json:"manual_zip,omitempty"`
	RollbackZip       string         `json:"rollback_zip,omitempty"`
	Deletes           []string       `json:"deletes,omitempty"`
	Diff              model.Diff     `json:"diff"`
	Message           string         `json:"message,omitempty"`
}

func isNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "404") || strings.Contains(s, "not found") || strings.Contains(s, "no such file") ||
		strings.Contains(s, "does not exist")
}

func (m *Manager) snapshotBefore(ctx context.Context, projectID string, adapter hosting.Adapter, dir string, files []string) (downloaded []string, err error) {
	for _, rel := range files {
		dst, err := workspace.SafeJoin(dir, rel)
		if err != nil {
			return downloaded, err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return downloaded, err
		}
		tmp, err := os.CreateTemp(filepath.Dir(dst), ".before-*")
		if err != nil {
			return downloaded, err
		}
		name := tmp.Name()
		ok := false
		func() {
			defer func() {
				tmp.Close()
				os.Remove(name) // unless it was moved into place
			}()
			derr := adapter.Download(ctx, rel, tmp)
			if derr != nil {
				if isNotFoundError(derr) {
					ok = true // nothing to back up
					return
				}
				err = derr
				return
			}
			// Windows cannot rename a file that is still open.
			if err = tmp.Close(); err != nil {
				return
			}
			if err = os.Rename(name, dst); err != nil {
				return
			}
			ok = true
		}()
		if err != nil {
			return downloaded, err
		}
		if ok {
			if _, statErr := os.Stat(dst); statErr == nil {
				downloaded = append(downloaded, rel)
			}
		}
	}
	return downloaded, nil
}

func (m *Manager) rollbackJournal(ctx context.Context, projectID string, adapter hosting.Adapter, state *State, j *Journal, emit func(hosting.Progress)) (model.Revision, error) {
	if emit == nil {
		emit = func(hosting.Progress) {}
	}
	cap := adapter.Capabilities()
	kind := adapter.Kind()

	if kind != model.HostManual && (len(j.BeforeFiles) > 0 || len(j.CreatedPaths) > 0) {
		beforeDir, err := m.absState(projectID, j.BeforeDir)
		if err != nil {
			return model.Revision{}, err
		}
		bundle := hosting.Bundle{
			WorkspaceDir: beforeDir,
			Update:       j.BeforeFiles,
			Deletes:      j.CreatedPaths,
		}
		if cap.Power {
			emit(hosting.Progress{Stage: "rollback", Message: "Stopping the server before restoring files"})
			_ = adapter.Power(ctx, hosting.PowerStop)
		}
		emit(hosting.Progress{Stage: "rollback", Message: "Restoring the previous server files"})
		if err := adapter.Deploy(ctx, bundle, emit); err != nil {
			return model.Revision{}, fmt.Errorf("restore previous files: %w", err)
		}
		if cap.Power {
			emit(hosting.Progress{Stage: "rollback", Message: "Starting the server again"})
			if err := adapter.Power(ctx, hosting.PowerStart); err != nil {
				return model.Revision{}, fmt.Errorf("start server after rollback: %w", err)
			}
			if cap.Logs {
				rctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
				_, _ = adapter.WaitReady(rctx, 90*time.Second, nil)
				cancel()
			}
		}
	}
	rev := model.Revision{ID: j.Revision}
	for i := range state.History {
		if state.History[i].ID == j.Revision {
			state.History[i].Status = model.StatusRolledBack
			state.History[i].Message = "Restored the files from before this sync"
			rev = state.History[i]
			break
		}
	}
	// For a manual host, make sure the rollback package exists beside the update package.
	if kind == model.HostManual && j.BeforeZip != "" && rev.RollbackZip == "" {
		exportDir := adapterExportDir(adapter, state.Target)
		if exportDir != "" {
			src, err := m.absState(projectID, j.BeforeZip)
			if err == nil {
				dst := filepath.Join(exportDir, fmt.Sprintf("commandblock-rollback-%d.zip", j.Revision))
				if err := workspace.CopyFile(src, dst, 0o644); err == nil {
					rev.RollbackZip = dst
					for i := range state.History {
						if state.History[i].ID == j.Revision {
							state.History[i].RollbackZip = dst
						}
					}
				}
			}
		}
	}
	state.Deployed = j.Previous.Clone()
	if state.Deployed == nil {
		state.Deployed = model.Manifest{}
	}
	if err := m.clearJournal(projectID, j.TargetID); err != nil {
		return rev, err
	}
	if err := m.SaveState(projectID, state); err != nil {
		return rev, err
	}
	return rev, nil
}

func adapterExportDir(adapter hosting.Adapter, target model.HostTarget) string {
	type exporter interface{ ExportDir() string }
	if e, ok := adapter.(exporter); ok {
		if d := e.ExportDir(); d != "" {
			return d
		}
	}
	return target.ExportDir
}

func (m *Manager) Sync(ctx context.Context, projectID string, target model.HostTarget, adapter hosting.Adapter, opts SyncOptions) (*SyncResult, error) {
	emit := opts.Emit
	if emit == nil {
		emit = func(hosting.Progress) {}
	}
	if adapter == nil {
		return nil, errors.New("no host connection configured")
	}
	if target.ID == "" {
		return nil, errors.New("host target has no id")
	}
	state, err := m.LoadState(projectID, target.ID)
	if err != nil {
		return nil, err
	}
	state.Target = target
	prev, jerr := m.LoadJournal(projectID, target.ID)
	if jerr != nil {
		return nil, jerr
	}
	if prev != nil {
		if prev.Phase == PhaseAwaiting {
			return nil, ErrAwaitingConfirmation
		}
		emit(hosting.Progress{Stage: "recover", Message: "Finishing an interrupted sync"})
		if _, rerr := m.rollbackJournal(ctx, projectID, adapter, state, prev, emit); rerr != nil {
			return nil, fmt.Errorf("recover interrupted sync: %w", rerr)
		}
	}

	managed, err := m.Store.RefreshManaged(projectID)
	if err != nil {
		return nil, err
	}
	diff := workspace.DiffManifests(managed, state.Deployed)
	if diff.Empty() {
		return &SyncResult{Message: "Everything is already in sync", Diff: diff}, nil
	}
	cap := adapter.Capabilities()
	if len(diff.Add)+len(diff.Update) > 0 && !cap.Write && adapter.Kind() != model.HostManual {
		return nil, errors.New("this host connection cannot upload files")
	}

	revID := state.Revision + 1
	if state.Revision > 0 {
		// History IDs continue from the highest one if a rolled-back revision kept its number.
		for _, h := range state.History {
			if h.ID >= revID {
				revID = h.ID + 1
			}
		}
	}
	now := time.Now().UTC()
	rev := model.Revision{
		ID:           revID,
		CreatedAt:    now,
		Status:       model.StatusPending,
		Adapter:      adapter.Kind(),
		FilesAdded:   len(diff.Add),
		FilesUpdated: len(diff.Update),
		FilesDeleted: len(diff.Delete),
		Bytes:        diff.Bytes,
	}
	revRelDir := path.Join("snapshots", target.ID, strconv.Itoa(revID))
	revDir, err := m.absState(projectID, revRelDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(revDir, 0o755); err != nil {
		return nil, err
	}

	// Drift check before changing anything on the server.
	checkPaths := make([]string, 0, len(diff.Update)+len(diff.Delete))
	for _, c := range diff.Update {
		checkPaths = append(checkPaths, c.Path)
	}
	for _, c := range diff.Delete {
		checkPaths = append(checkPaths, c.Path)
	}
	if cap.List && len(checkPaths) > 0 && len(state.Deployed) > 0 {
		remote, err := adapter.Snapshot(ctx, checkPaths)
		if err != nil {
			return nil, fmt.Errorf("check server files: %w", err)
		}
		var drift []Drift
		seen := map[string]bool{}
		for _, c := range diff.Changes() {
			if c.Kind == model.ChangeAdd || seen[c.Path] {
				continue
			}
			seen[c.Path] = true
			prev, had := state.Deployed[c.Path]
			rf, exists := remote[c.Path]
			if !had {
				continue
			}
			if exists && rf.Size != prev.Size {
				drift = append(drift, Drift{Path: c.Path, LocalSize: c.Size, RemoteSize: rf.Size})
			}
			if !exists && c.Kind == model.ChangeDelete {
				continue
			}
		}
		if len(drift) > 0 {
			if opts.ConfirmDrift == nil {
				return nil, &DriftError{Drift: drift}
			}
			ok, cerr := opts.ConfirmDrift(ctx, drift)
			if cerr != nil {
				return nil, cerr
			}
			if !ok {
				return nil, errors.New("sync canceled because files on the server changed outside CommandBlock")
			}
		}
	}

	// Snapshot remote versions of files that will be replaced or removed.
	beforeRel := path.Join(revRelDir, "before")
	beforeAbs, err := m.absState(projectID, beforeRel)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(beforeAbs, 0o755); err != nil {
		return nil, err
	}
	snapshotPaths := make([]string, 0, len(diff.Update)+len(diff.Delete))
	for _, c := range diff.Update {
		snapshotPaths = append(snapshotPaths, c.Path)
	}
	for _, c := range diff.Delete {
		snapshotPaths = append(snapshotPaths, c.Path)
	}
	var beforeFiles []string
	var beforeZipRel string
	if adapter.Kind() == model.HostManual {
		// Manual hosts have no file API; keep a local mirror of the files that were last
		// uploaded so an update package can carry a rollback copy of what it replaces.
		mirrorDir, err := m.absState(projectID, path.Join("deploy", target.ID, "deployed-files"))
		if err != nil {
			return nil, err
		}
		for _, rel := range snapshotPaths {
			src, err := workspace.SafeJoin(mirrorDir, rel)
			if err != nil {
				return nil, err
			}
			if _, err := os.Stat(src); err != nil {
				continue
			}
			dst, err := workspace.SafeJoin(beforeAbs, rel)
			if err != nil {
				return nil, err
			}
			if err := workspace.CopyFile(src, dst, 0o644); err != nil {
				return nil, err
			}
			beforeFiles = append(beforeFiles, rel)
		}
	} else if cap.Backup && len(snapshotPaths) > 0 {
		beforeFiles, err = m.snapshotBefore(ctx, projectID, adapter, beforeAbs, snapshotPaths)
		if err != nil {
			return nil, fmt.Errorf("back up files on the server: %w", err)
		}
	}
	if len(beforeFiles) > 0 {
		beforeZipRel = path.Join(revRelDir, "before.zip")
		beforeZipAbs, err := m.absState(projectID, beforeZipRel)
		if err != nil {
			return nil, err
		}
		if err := workspace.WriteZipFromRoot(beforeZipAbs, beforeAbs, beforeFiles); err != nil {
			return nil, fmt.Errorf("package rollback files: %w", err)
		}
		rev.BeforePath = beforeZipRel
	}

	updatePaths := make([]string, 0, len(diff.Add)+len(diff.Update))
	for _, c := range diff.Add {
		updatePaths = append(updatePaths, c.Path)
	}
	for _, c := range diff.Update {
		updatePaths = append(updatePaths, c.Path)
	}
	createdPaths := make([]string, 0, len(diff.Add))
	for _, c := range diff.Add {
		createdPaths = append(createdPaths, c.Path)
	}
	var bundleZipRel string
	var newDirRel string
	if adapter.Kind() == model.HostManual {
		bundleZipRel = path.Join(revRelDir, "update.zip")
		bundleZipAbs, err := m.absState(projectID, bundleZipRel)
		if err != nil {
			return nil, err
		}
		if err := workspace.WriteZipFromRoot(bundleZipAbs, m.Store.WorkspaceDir(projectID), updatePaths); err != nil {
			return nil, err
		}
		rev.BundlePath = bundleZipRel
		newDirRel = path.Join(revRelDir, "new")
		newAbs, err := m.absState(projectID, newDirRel)
		if err != nil {
			return nil, err
		}
		for _, rel := range updatePaths {
			src, err := m.Store.WorkspacePath(projectID, rel)
			if err != nil {
				return nil, err
			}
			dst, err := workspace.SafeJoin(newAbs, rel)
			if err != nil {
				return nil, err
			}
			if err := workspace.CopyFile(src, dst, 0o644); err != nil {
				return nil, err
			}
		}
	}

	j := &Journal{
		TargetID:     target.ID,
		Revision:     revID,
		StartedAt:    now,
		Phase:        PhasePrepared,
		Adapter:      adapter.Kind(),
		Previous:     state.Deployed.Clone(),
		New:          managed.Clone(),
		Diff:         diff,
		BeforeDir:    beforeRel,
		BeforeZip:    beforeZipRel,
		BeforeFiles:  beforeFiles,
		CreatedPaths: createdPaths,
		BundleZip:    bundleZipRel,
		NewDir:       newDirRel,
	}
	if j.Previous == nil {
		j.Previous = model.Manifest{}
	}
	if j.New == nil {
		j.New = model.Manifest{}
	}

	// Persist the revision as pending and the journal before touching the server.
	state.History = append(state.History, rev)
	if len(state.History) > 100 {
		state.History = state.History[len(state.History)-100:]
	}
	if err := m.SaveState(projectID, state); err != nil {
		return nil, err
	}
	if err := m.saveJournal(projectID, j); err != nil {
		return nil, err
	}

	updateRevision := func(fn func(*model.Revision)) {
		for i := range state.History {
			if state.History[i].ID == revID {
				fn(&state.History[i])
				rev = state.History[i]
				return
			}
		}
	}
	failEarly := func(err error) (*SyncResult, error) {
		updateRevision(func(r *model.Revision) {
			r.Status = model.StatusFailed
			r.Message = err.Error()
		})
		_ = m.clearJournal(projectID, target.ID)
		_ = m.SaveState(projectID, state)
		state.LastStatus = "failed"
		return nil, err
	}

	bundle := hosting.Bundle{
		Name:         fmt.Sprintf("commandblock-update-%d.zip", revID),
		WorkspaceDir: m.Store.WorkspaceDir(projectID),
		Update:       updatePaths,
		Deletes:      pathList(diff.Delete),
		TotalBytes:   diff.Bytes,
	}
	if bundleZipRel != "" {
		bundle.ZipPath, _ = m.absState(projectID, bundleZipRel)
	}

	if adapter.Kind() == model.HostManual {
		if err := adapter.Deploy(ctx, bundle, emit); err != nil {
			return failEarly(err)
		}
		exportDir := adapterExportDir(adapter, target)
		var updateZipPath, rollbackZipPath string
		if exportDir != "" {
			updateZipPath = filepath.Join(exportDir, bundle.Name)
			if rev.BeforePath != "" {
				src, err := m.absState(projectID, rev.BeforePath)
				if err == nil {
					dst := filepath.Join(exportDir, fmt.Sprintf("commandblock-rollback-%d.zip", revID))
					if err := workspace.CopyFile(src, dst, 0o644); err != nil {
						return failEarly(err)
					}
					rollbackZipPath = dst
				}
			}
		}
		updateRevision(func(r *model.Revision) {
			r.Status = model.StatusAwaiting
			r.BeforePath = rev.BeforePath
			r.BundlePath = rev.BundlePath
			r.RollbackZip = rollbackZipPath
			r.Message = "Waiting for you to upload the ZIP and restart the server"
		})
		j.Phase = PhaseAwaiting
		j.Message = updateZipPath
		if err := m.saveJournal(projectID, j); err != nil {
			return nil, err
		}
		if err := m.SaveState(projectID, state); err != nil {
			return nil, err
		}
		return &SyncResult{
			Revision:          rev,
			RevisionID:        revID,
			NeedsConfirmation: true,
			ManualHost:        true,
			ManualZip:         updateZipPath,
			RollbackZip:       rollbackZipPath,
			Deletes:           pathList(diff.Delete),
			Diff:              diff,
			Message:           "Update package ready",
		}, nil
	}

	// Automatic or SFTP hosts.
	if cap.Power {
		emit(hosting.Progress{Stage: "stop", Message: "Stopping the server"})
		if err := adapter.Power(ctx, hosting.PowerStop); err != nil {
			return failEarly(fmt.Errorf("stop server: %w", err))
		}
		j.Phase = PhaseStopped
		_ = m.saveJournal(projectID, j)
	}
	emit(hosting.Progress{Stage: "upload", Message: "Uploading changed files", Total: diff.Bytes})
	if err := adapter.Deploy(ctx, bundle, emit); err != nil {
		// Files may be partially uploaded; try to restore before reporting.
		rctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		_, rerr := m.rollbackJournal(rctx, projectID, adapter, state, j, emit)
		cancel()
		if rerr != nil {
			return nil, fmt.Errorf("upload failed: %w (and restoring previous files also failed: %v)", err, rerr)
		}
		return nil, fmt.Errorf("upload failed, previous server files were restored: %w", err)
	}
	j.Phase = PhaseUploaded
	_ = m.saveJournal(projectID, j)

	if cap.Power {
		emit(hosting.Progress{Stage: "start", Message: "Starting the server"})
		if err := adapter.Power(ctx, hosting.PowerStart); err != nil {
			rctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			_, rerr := m.rollbackJournal(rctx, projectID, adapter, state, j, emit)
			cancel()
			if rerr != nil {
				return nil, fmt.Errorf("start failed: %w (rollback also failed: %v)", err, rerr)
			}
			return nil, fmt.Errorf("start failed, previous server files were restored: %w", err)
		}
		j.Phase = PhaseStarted
		_ = m.saveJournal(projectID, j)
		emit(hosting.Progress{Stage: "verify", Message: "Checking that the server starts cleanly"})
		report, werr := adapter.WaitReady(ctx, opts.ReadyTimeout, emit)
		if werr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// Could not inspect startup; treat as failure if ready never observed.
			report.Ready = false
			report.Errors = append(report.Errors, werr.Error())
		}
		if !report.Ready {
			reason := "server did not report a clean startup"
			if report.TimedOut {
				reason = "server did not finish starting in time"
			}
			if len(report.Errors) > 0 {
				reason += ": " + report.Errors[0]
			}
			rctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
			_, rerr := m.rollbackJournal(rctx, projectID, adapter, state, j, emit)
			cancel()
			if rerr != nil {
				return nil, fmt.Errorf("sync failed: %s (automatic rollback also failed: %v)", reason, rerr)
			}
			return nil, fmt.Errorf("sync failed and was rolled back automatically: %s", reason)
		}
		j.Phase = PhaseDone
		state.Deployed = managed.Clone()
		state.Revision = revID
		state.LastStatus = "verified"
		updateRevision(func(r *model.Revision) {
			r.Status = model.StatusVerified
			r.Message = "Server started cleanly"
		})
		_ = m.clearJournal(projectID, target.ID)
		if err := m.SaveState(projectID, state); err != nil {
			return nil, err
		}
		return &SyncResult{Revision: rev, RevisionID: revID, Diff: diff, Message: "Synced and server started cleanly"}, nil
	}

	// SFTP: files uploaded, restart must be done in the host panel.
	state.Deployed = managed.Clone()
	state.Revision = revID
	state.LastStatus = "awaiting_confirmation"
	updateRevision(func(r *model.Revision) {
		r.Status = model.StatusAwaiting
		r.Message = "Files uploaded — waiting for you to restart the server in your host panel"
	})
	j.Phase = PhaseAwaiting
	if err := m.saveJournal(projectID, j); err != nil {
		return nil, err
	}
	if err := m.SaveState(projectID, state); err != nil {
		return nil, err
	}
	return &SyncResult{
		Revision:          rev,
		RevisionID:        revID,
		NeedsConfirmation: true,
		Diff:              diff,
		Message:           "Files uploaded",
	}, nil
}

func pathList(changes []model.Change) []string {
	out := make([]string, 0, len(changes))
	for _, c := range changes {
		out = append(out, c.Path)
	}
	return out
}

// Confirm marks a sync as verified after the user restarted the server (SFTP) or
// uploaded the ZIP (manual host).
func (m *Manager) Confirm(projectID, targetID string) (model.Revision, error) {
	state, err := m.LoadState(projectID, targetID)
	if err != nil {
		return model.Revision{}, err
	}
	j, err := m.LoadJournal(projectID, targetID)
	if err != nil {
		return model.Revision{}, err
	}
	if j == nil || j.Phase != PhaseAwaiting {
		return model.Revision{}, errors.New("there is no sync waiting for confirmation")
	}
	rev := model.Revision{ID: j.Revision}
	for i := range state.History {
		if state.History[i].ID == j.Revision {
			state.History[i].Status = model.StatusVerified
			state.History[i].Message = "Confirmed by you: server is running"
			rev = state.History[i]
			break
		}
	}
	if j.Adapter == model.HostManual {
		// Update the local mirror of what the host now has, so later update packages can
		// include a rollback copy of the files they replace.
		if j.NewDir != "" {
			newAbs, err := m.absState(projectID, j.NewDir)
			if err != nil {
				return model.Revision{}, err
			}
			mirrorAbs, err := m.absState(projectID, path.Join("deploy", targetID, "deployed-files"))
			if err != nil {
				return model.Revision{}, err
			}
			for _, c := range j.Diff.Changes() {
				switch c.Kind {
				case model.ChangeAdd, model.ChangeUpdate:
					src, err := workspace.SafeJoin(newAbs, c.Path)
					if err != nil {
						return model.Revision{}, err
					}
					if _, err := os.Stat(src); err != nil {
						continue
					}
					dst, err := workspace.SafeJoin(mirrorAbs, c.Path)
					if err != nil {
						return model.Revision{}, err
					}
					if err := workspace.CopyFile(src, dst, 0o644); err != nil {
						return model.Revision{}, err
					}
				case model.ChangeDelete:
					dst, err := workspace.SafeJoin(mirrorAbs, c.Path)
					if err != nil {
						return model.Revision{}, err
					}
					if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
						return model.Revision{}, err
					}
				}
			}
		}
		state.Deployed = j.New.Clone()
		if state.Deployed == nil {
			state.Deployed = model.Manifest{}
		}
		state.Revision = j.Revision
	}
	state.LastStatus = "verified"
	if err := m.clearJournal(projectID, targetID); err != nil {
		return rev, err
	}
	if err := m.SaveState(projectID, state); err != nil {
		return rev, err
	}
	return rev, nil
}

// Rollback undoes the sync that is awaiting confirmation.
func (m *Manager) Rollback(ctx context.Context, projectID, targetID string, adapter hosting.Adapter, emit func(hosting.Progress)) (model.Revision, error) {
	state, err := m.LoadState(projectID, targetID)
	if err != nil {
		return model.Revision{}, err
	}
	j, err := m.LoadJournal(projectID, targetID)
	if err != nil {
		return model.Revision{}, err
	}
	if j == nil {
		return model.Revision{}, errors.New("there is no pending sync to undo")
	}
	if j.Phase != PhaseAwaiting && j.Phase != PhasePrepared && j.Phase != PhaseStopped && j.Phase != PhaseUploaded && j.Phase != PhaseStarted {
		return model.Revision{}, fmt.Errorf("cannot undo a sync in phase %q", j.Phase)
	}
	return m.rollbackJournal(ctx, projectID, adapter, state, j, emit)
}
