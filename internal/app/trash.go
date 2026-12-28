package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const squeezeTrashDirectory = ".squeeze-trash"

type RecoveryStatus struct {
	Count          int   `json:"count"`
	Bytes          int64 `json:"bytes"`
	PendingReviews int   `json:"pendingReviews"`
}

type RecoveryCleanupResult struct {
	Removed    int   `json:"removed"`
	FreedBytes int64 `json:"freedBytes"`
}

func (m *jobManager) currentCleanupSettings() (CleanupSettings, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return m.store.cleanupSettings(ctx)
}

func (m *jobManager) recoveryStatus() RecoveryStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var status RecoveryStatus
	for _, job := range m.jobs {
		for _, task := range job.Tasks {
			if task.State == "completed" && task.ReviewDecision == "" {
				status.PendingReviews++
			}
			if !task.UndoAvailable {
				continue
			}
			status.Count++
			if task.ReviewDecision == "approved" {
				status.Bytes += task.InputBytes
			} else if task.ReviewDecision == "rejected" {
				status.Bytes += task.OutputBytes
			}
		}
	}
	return status
}

func (m *jobManager) emptyRecoveryFolder() (RecoveryCleanupResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, job := range m.jobs {
		for _, task := range job.Tasks {
			if task.State == "completed" && task.ReviewDecision == "" {
				return RecoveryCleanupResult{}, errors.New("review every completed output before emptying the recovery folder")
			}
		}
	}

	var result RecoveryCleanupResult
	changedJobs := make(map[string]*Job)
	for _, job := range m.jobs {
		for index := range job.Tasks {
			task := &job.Tasks[index]
			if !task.UndoAvailable || task.TrashRecordID == 0 {
				continue
			}
			_, inside, splitErr := m.fs.split(task.RecycledPath)
			if splitErr != nil || !strings.HasPrefix(filepath.ToSlash(inside), squeezeTrashDirectory+"/files/") {
				return result, errors.New("refusing to remove a file outside the Squeeze recovery folder")
			}
			absolute, _, err := m.fs.resolve(task.RecycledPath)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return result, fmt.Errorf("locate recovery item: %w", err)
			}
			var size int64
			if err == nil {
				info, statErr := os.Stat(absolute)
				if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
					return result, fmt.Errorf("inspect recovery item: %w", statErr)
				}
				if statErr == nil {
					size = info.Size()
					if removeErr := os.Remove(absolute); removeErr != nil {
						return result, fmt.Errorf("permanently delete recovery item: %w", removeErr)
					}
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			markErr := m.store.markTrashPurged(ctx, task.TrashRecordID)
			cancel()
			if markErr != nil {
				return result, markErr
			}
			task.UndoAvailable = false
			task.TrashRecordID = 0
			task.RecycledPath = ""
			task.CleanupMode = "recovery_purged"
			result.Removed++
			result.FreedBytes += size
			changedJobs[job.ID] = job
		}
	}
	for _, job := range changedJobs {
		if err := m.persist(cloneJob(job)); err != nil {
			return result, err
		}
	}
	if result.Removed > 0 {
		for _, folder := range m.fs.folders {
			_ = os.Remove(filepath.Join(folder.root, squeezeTrashDirectory, "files"))
			_ = os.Remove(filepath.Join(folder.root, squeezeTrashDirectory))
		}
	}
	return result, nil
}

func (m *jobManager) moveToTrash(
	jobID string,
	taskID string,
	decision string,
	relativePath string,
) (TrashRecord, error) {
	source, info, err := m.fs.isRegular(relativePath)
	if err != nil {
		return TrashRecord{}, err
	}
	folder, _, err := m.fs.split(relativePath)
	if err != nil {
		return TrashRecord{}, err
	}
	if info.Size() == 0 {
		return TrashRecord{}, errors.New("refusing to move an empty file to the recovery folder")
	}
	filesDirectory, err := secureTrashFilesDirectory(folder)
	if err != nil {
		return TrashRecord{}, err
	}
	filename := randomID() + "-" + filepath.Base(source)
	target := filepath.Join(filesDirectory, filename)
	if !pathWithin(folder.root, target) {
		return TrashRecord{}, errUnsafePath
	}
	if err := os.Rename(source, target); err != nil {
		return TrashRecord{}, fmt.Errorf("move file into the Squeeze recovery folder: %w", err)
	}
	trashedRelative, err := filepath.Rel(folder.root, target)
	if err != nil {
		_ = os.Rename(target, source)
		return TrashRecord{}, fmt.Errorf("resolve recovery-folder path: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	record, err := m.store.recordTrash(
		ctx,
		m.root,
		jobID,
		taskID,
		decision,
		filepath.ToSlash(relativePath),
		folder.relative(filepath.ToSlash(trashedRelative)),
	)
	if err != nil {
		if rollbackErr := os.Rename(target, source); rollbackErr != nil {
			return TrashRecord{}, fmt.Errorf("%v; rollback failed: %w", err, rollbackErr)
		}
		return TrashRecord{}, err
	}
	return record, nil
}

func (m *jobManager) restoreFromTrash(recordID int64) (TrashRecord, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	record, err := m.store.trashRecord(ctx, recordID)
	if err != nil {
		return TrashRecord{}, err
	}
	if record.Root != m.root {
		from, err := newSandbox(record.Root)
		if err != nil {
			return TrashRecord{}, fmt.Errorf("open the library of the recovery item: %w", err)
		}
		original, originalOK := m.fs.convertLibraryPath(from, record.OriginalPath)
		trashed, trashedOK := m.fs.convertLibraryPath(from, record.TrashedPath)
		if !originalOK || !trashedOK {
			return TrashRecord{}, errors.New("recovery record not found")
		}
		record.OriginalPath, record.TrashedPath = original, trashed
	}
	if record.Status != "trashed" {
		return TrashRecord{}, errors.New("this recovery item was already restored")
	}
	source, _, err := m.fs.resolve(record.TrashedPath)
	if err != nil {
		return TrashRecord{}, fmt.Errorf("locate recovery item: %w", err)
	}
	destination, _, err := m.fs.outputPath(record.OriginalPath)
	if err != nil {
		return TrashRecord{}, fmt.Errorf("resolve original restore path: %w", err)
	}
	if _, err := os.Stat(destination); err == nil {
		return TrashRecord{}, errors.New("the original path is occupied; move that file before undoing")
	} else if !errors.Is(err, os.ErrNotExist) {
		return TrashRecord{}, fmt.Errorf("inspect original restore path: %w", err)
	}
	if err := os.Rename(source, destination); err != nil {
		return TrashRecord{}, fmt.Errorf("restore file from the Squeeze recovery folder: %w", err)
	}
	if err := m.store.markTrashRestored(ctx, record.ID); err != nil {
		if rollbackErr := os.Rename(destination, source); rollbackErr != nil {
			return TrashRecord{}, fmt.Errorf("%v; rollback failed: %w", err, rollbackErr)
		}
		return TrashRecord{}, err
	}
	record.Status = "restored"
	restoredAt := time.Now()
	record.RestoredAt = &restoredAt
	return record, nil
}

// secureTrashFilesDirectory returns the recovery folder inside the media
// folder that holds the file, so moving a file there never crosses drives.
func secureTrashFilesDirectory(folder *sandboxFolder) (string, error) {
	trashRoot := filepath.Join(folder.root, squeezeTrashDirectory)
	filesDirectory := filepath.Join(trashRoot, "files")
	for _, directory := range []string{trashRoot, filesDirectory} {
		info, err := os.Lstat(directory)
		switch {
		case errors.Is(err, os.ErrNotExist):
			if err := os.Mkdir(directory, 0o700); err != nil {
				return "", fmt.Errorf("create Squeeze recovery folder: %w", err)
			}
		case err != nil:
			return "", fmt.Errorf("inspect Squeeze recovery folder: %w", err)
		case info.Mode()&os.ModeSymlink != 0 || !info.IsDir():
			return "", errors.New("the Squeeze recovery path is not a safe directory")
		}
		real, err := filepath.EvalSymlinks(directory)
		if err != nil || !pathWithin(folder.realRoot, real) {
			return "", errors.New("the Squeeze recovery folder escapes the configured media root")
		}
	}
	return filesDirectory, nil
}
