package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const currentSchemaVersion = 7

const (
	cleanupModeRecovery  = "recovery"
	cleanupModePermanent = "permanent"
)

type CleanupSettings struct {
	Mode string `json:"mode"`
}

type RecentFolder struct {
	ID            int64      `json:"id"`
	Path          string     `json:"path"`
	Paths         []string   `json:"paths"`
	Name          string     `json:"name"`
	Pinned        bool       `json:"pinned"`
	LastOpenedAt  time.Time  `json:"lastOpenedAt"`
	LastScannedAt *time.Time `json:"lastScannedAt,omitempty"`
	ScanPath      string     `json:"scanPath"`
	Recursive     bool       `json:"recursive"`
	Status        string     `json:"status"`
	VideoCount    int        `json:"videoCount"`
	TotalBytes    int64      `json:"totalBytes"`
	Active        bool       `json:"active"`
}

type SavedFilter struct {
	ID        int64           `json:"id"`
	Name      string          `json:"name"`
	Filters   json.RawMessage `json:"filters"`
	CreatedAt time.Time       `json:"createdAt"`
	UpdatedAt time.Time       `json:"updatedAt"`
}

type TrashRecord struct {
	ID           int64
	Root         string
	JobID        string
	TaskID       string
	Decision     string
	OriginalPath string
	TrashedPath  string
	Status       string
	MovedAt      time.Time
	RestoredAt   *time.Time
}

type scannedFile struct {
	Path       string
	Name       string
	Directory  string
	Extension  string
	Size       int64
	ModifiedAt time.Time
	Video      *Video
	Probed     bool
	ProbeError string
}

type libraryStore struct {
	db   *sql.DB
	path string
}

func openLibraryStore(dataDir string) (*libraryStore, error) {
	if dataDir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return nil, fmt.Errorf("locate user data directory: %w", err)
		}
		dataDir = filepath.Join(base, "squeeze")
	}
	absolute, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve data directory: %w", err)
	}
	if err := os.MkdirAll(absolute, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	databasePath := filepath.Join(absolute, "squeeze.db")
	dsn := sqliteURL(databasePath) + "?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_time_format=sqlite"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open library database: %w", err)
	}
	db.SetMaxOpenConns(1)
	store := &libraryStore{db: db, path: databasePath}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("connect to library database: %w", err)
	}
	if err := store.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

// sqliteURL turns a database path into the file: URI the driver expects.
// A Windows path needs forward slashes and a leading slash (file:///C:/...);
// as-is its drive letter is read as the URI authority and the open fails.
func sqliteURL(path string) string {
	if looksLikeWindowsPath(path) {
		path = strings.ReplaceAll(path, `\`, "/")
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
	}
	return (&url.URL{Scheme: "file", Path: path}).String()
}

func (s *libraryStore) Close() error {
	return s.db.Close()
}

func (s *libraryStore) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY,
			applied_at INTEGER NOT NULL
		)
	`); err != nil {
		return fmt.Errorf("create migration table: %w", err)
	}
	var version int
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version > currentSchemaVersion {
		return fmt.Errorf("library database schema %d is newer than supported schema %d", version, currentSchemaVersion)
	}
	if version == 0 {
		if err := s.applyMigrationOne(ctx); err != nil {
			return err
		}
		version = 1
	}
	if version == 1 {
		if err := s.applyMigrationTwo(ctx); err != nil {
			return err
		}
		version = 2
	}
	if version == 2 {
		if err := s.applyMigrationThree(ctx); err != nil {
			return err
		}
		version = 3
	}
	if version == 3 {
		if err := s.applyMigrationFour(ctx); err != nil {
			return err
		}
		version = 4
	}
	if version == 4 {
		if err := s.applyMigrationFive(ctx); err != nil {
			return err
		}
		version = 5
	}
	if version == 5 {
		if err := s.applyMigrationSix(ctx); err != nil {
			return err
		}
		version = 6
	}
	if version == 6 {
		if err := s.applyMigrationSeven(ctx); err != nil {
			return err
		}
		version = 7
	}
	if version != currentSchemaVersion {
		return fmt.Errorf("library database migration stopped at schema %d", version)
	}
	return nil
}

func (s *libraryStore) applyMigrationSeven(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin schema migration: %w", err)
	}
	defer tx.Rollback()
	for _, statement := range []string{
		`ALTER TABLE media_files ADD COLUMN output_grew_at INTEGER`,
		`ALTER TABLE media_files ADD COLUMN output_grew_note TEXT NOT NULL DEFAULT ''`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("apply schema migration 7: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version, applied_at) VALUES(7, ?)`, time.Now().UnixMilli()); err != nil {
		return fmt.Errorf("record schema migration 7: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit schema migration 7: %w", err)
	}
	return nil
}

func (s *libraryStore) applyMigrationSix(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin schema migration: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		CREATE TABLE app_settings (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			updated_at INTEGER NOT NULL
		)
	`); err != nil {
		return fmt.Errorf("apply schema migration 6: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO app_settings(key, value, updated_at)
		VALUES('cleanup_mode', ?, ?)
	`, cleanupModeRecovery, time.Now().UnixMilli()); err != nil {
		return fmt.Errorf("initialize cleanup setting: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version, applied_at) VALUES(6, ?)`, time.Now().UnixMilli()); err != nil {
		return fmt.Errorf("record schema migration 6: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit schema migration 6: %w", err)
	}
	return nil
}

func (s *libraryStore) applyMigrationFive(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin schema migration: %w", err)
	}
	defer tx.Rollback()
	statements := []string{
		`CREATE TABLE trash_records (
			id INTEGER PRIMARY KEY,
			folder_id INTEGER NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
			job_id TEXT NOT NULL,
			task_id TEXT NOT NULL,
			decision TEXT NOT NULL,
			original_path TEXT NOT NULL,
			trashed_path TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'trashed',
			moved_at INTEGER NOT NULL,
			restored_at INTEGER
		)`,
		`CREATE INDEX trash_records_job_task ON trash_records(job_id, task_id, status)`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("apply schema migration 5: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version, applied_at) VALUES(5, ?)`, time.Now().UnixMilli()); err != nil {
		return fmt.Errorf("record schema migration 5: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit schema migration 5: %w", err)
	}
	return nil
}

func (s *libraryStore) applyMigrationFour(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin schema migration: %w", err)
	}
	defer tx.Rollback()
	statements := []string{
		`CREATE TABLE jobs (
			id TEXT PRIMARY KEY,
			folder_id INTEGER NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
			status TEXT NOT NULL,
			snapshot_json TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE INDEX jobs_folder_created ON jobs(folder_id, created_at DESC)`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("apply schema migration 4: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version, applied_at) VALUES(4, ?)`, time.Now().UnixMilli()); err != nil {
		return fmt.Errorf("record schema migration 4: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit schema migration 4: %w", err)
	}
	return nil
}

func (s *libraryStore) applyMigrationThree(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin schema migration: %w", err)
	}
	defer tx.Rollback()
	statements := []string{
		`CREATE TABLE sample_estimates (
			cache_key TEXT PRIMARY KEY,
			folder_id INTEGER NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
			relative_path TEXT NOT NULL,
			source_size INTEGER NOT NULL,
			modified_at INTEGER NOT NULL,
			settings_json TEXT NOT NULL,
			result_json TEXT NOT NULL,
			created_at INTEGER NOT NULL
		)`,
		`CREATE INDEX sample_estimates_folder_path ON sample_estimates(folder_id, relative_path)`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("apply schema migration 3: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version, applied_at) VALUES(3, ?)`, time.Now().UnixMilli()); err != nil {
		return fmt.Errorf("record schema migration 3: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit schema migration 3: %w", err)
	}
	return nil
}

func (s *libraryStore) applyMigrationTwo(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin schema migration: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		CREATE TABLE saved_filters (
			id INTEGER PRIMARY KEY,
			name TEXT NOT NULL UNIQUE COLLATE NOCASE,
			filters_json TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)
	`); err != nil {
		return fmt.Errorf("apply schema migration 2: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version, applied_at) VALUES(2, ?)`, time.Now().UnixMilli()); err != nil {
		return fmt.Errorf("record schema migration 2: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit schema migration 2: %w", err)
	}
	return nil
}

func (s *libraryStore) applyMigrationOne(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin schema migration: %w", err)
	}
	defer tx.Rollback()
	statements := []string{
		`CREATE TABLE folders (
			id INTEGER PRIMARY KEY,
			canonical_path TEXT NOT NULL UNIQUE,
			display_path TEXT NOT NULL,
			name TEXT NOT NULL,
			pinned INTEGER NOT NULL DEFAULT 0,
			last_opened_at INTEGER NOT NULL,
			last_scanned_at INTEGER,
			scan_path TEXT NOT NULL DEFAULT '.',
			recursive INTEGER NOT NULL DEFAULT 1,
			status TEXT NOT NULL DEFAULT 'ready',
			video_count INTEGER NOT NULL DEFAULT 0,
			total_bytes INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE scan_runs (
			id INTEGER PRIMARY KEY,
			folder_id INTEGER NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
			scan_path TEXT NOT NULL,
			recursive INTEGER NOT NULL,
			started_at INTEGER NOT NULL,
			finished_at INTEGER NOT NULL,
			discovered_count INTEGER NOT NULL,
			probed_count INTEGER NOT NULL,
			reused_count INTEGER NOT NULL,
			warning_count INTEGER NOT NULL,
			status TEXT NOT NULL
		)`,
		`CREATE TABLE media_files (
			id INTEGER PRIMARY KEY,
			folder_id INTEGER NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
			relative_path TEXT NOT NULL,
			name TEXT NOT NULL,
			directory TEXT NOT NULL,
			extension TEXT NOT NULL,
			size INTEGER NOT NULL,
			duration REAL NOT NULL DEFAULT 0,
			bytes_per_second REAL NOT NULL DEFAULT 0,
			width INTEGER NOT NULL DEFAULT 0,
			height INTEGER NOT NULL DEFAULT 0,
			codec TEXT NOT NULL DEFAULT '',
			bitrate INTEGER NOT NULL DEFAULT 0,
			fps REAL NOT NULL DEFAULT 0,
			modified_at INTEGER NOT NULL,
			present INTEGER NOT NULL DEFAULT 1,
			probe_error TEXT NOT NULL DEFAULT '',
			first_seen_at INTEGER NOT NULL,
			last_seen_at INTEGER NOT NULL,
			last_probed_at INTEGER,
			UNIQUE(folder_id, relative_path)
		)`,
		`CREATE INDEX media_files_folder_present ON media_files(folder_id, present)`,
		`CREATE INDEX media_files_folder_directory ON media_files(folder_id, directory)`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("apply schema migration: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version, applied_at) VALUES(1, ?)`, time.Now().UnixMilli()); err != nil {
		return fmt.Errorf("record schema migration: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit schema migration: %w", err)
	}
	return nil
}

func (s *libraryStore) touchFolder(ctx context.Context, path, displayPath, name string) (RecentFolder, error) {
	now := time.Now()
	if displayPath == "" {
		displayPath = path
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO folders(
			canonical_path, display_path, name, last_opened_at, status, created_at, updated_at
		) VALUES(?, ?, ?, ?, 'ready', ?, ?)
		ON CONFLICT(canonical_path) DO UPDATE SET
			display_path = excluded.display_path,
			name = excluded.name,
			last_opened_at = excluded.last_opened_at,
			status = 'ready',
			updated_at = excluded.updated_at
	`, path, displayPath, name, now.UnixMilli(), now.UnixMilli(), now.UnixMilli())
	if err != nil {
		return RecentFolder{}, fmt.Errorf("remember media folder: %w", err)
	}
	return s.folderByPath(ctx, path)
}

func (s *libraryStore) folderByPath(ctx context.Context, path string) (RecentFolder, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, canonical_path, name, pinned, last_opened_at, last_scanned_at,
		       scan_path, recursive, status, video_count, total_bytes
		FROM folders WHERE canonical_path = ?
	`, path)
	return scanRecentFolder(row)
}

func (s *libraryStore) recentFolders(ctx context.Context) ([]RecentFolder, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, canonical_path, name, pinned, last_opened_at, last_scanned_at,
		       scan_path, recursive, status, video_count, total_bytes
		FROM folders
		ORDER BY pinned DESC, last_opened_at DESC
	`)
	if err != nil {
		return nil, fmt.Errorf("list recent folders: %w", err)
	}
	defer rows.Close()
	folders := make([]RecentFolder, 0)
	for rows.Next() {
		folder, err := scanRecentFolder(rows)
		if err != nil {
			return nil, err
		}
		for _, path := range folder.Paths {
			if info, statErr := os.Stat(path); statErr != nil || !info.IsDir() {
				folder.Status = "missing"
			}
		}
		folders = append(folders, folder)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list recent folders: %w", err)
	}
	return folders, nil
}

type rowScanner interface {
	Scan(...any) error
}

func scanRecentFolder(row rowScanner) (RecentFolder, error) {
	var (
		folder       RecentFolder
		pinned       int
		recursive    int
		openedMillis int64
		scanned      sql.NullInt64
	)
	if err := row.Scan(
		&folder.ID,
		&folder.Path,
		&folder.Name,
		&pinned,
		&openedMillis,
		&scanned,
		&folder.ScanPath,
		&recursive,
		&folder.Status,
		&folder.VideoCount,
		&folder.TotalBytes,
	); err != nil {
		return RecentFolder{}, fmt.Errorf("read recent folder: %w", err)
	}
	folder.Paths = libraryRoots(folder.Path)
	folder.Pinned = pinned != 0
	folder.Recursive = recursive != 0
	folder.LastOpenedAt = time.UnixMilli(openedMillis)
	if scanned.Valid {
		value := time.UnixMilli(scanned.Int64)
		folder.LastScannedAt = &value
	}
	return folder, nil
}

func (s *libraryStore) mostRecentFolder(ctx context.Context) (RecentFolder, bool, error) {
	folders, err := s.recentFolders(ctx)
	if err != nil {
		return RecentFolder{}, false, err
	}
	for _, folder := range folders {
		if folder.Status == "ready" {
			return folder, true, nil
		}
	}
	return RecentFolder{}, false, nil
}

func (s *libraryStore) mediaIndex(ctx context.Context, root string) (map[string]Video, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.relative_path, m.name, m.directory, m.size, m.duration,
		       m.bytes_per_second, m.width, m.height, m.codec, m.bitrate, m.fps,
		       m.modified_at, m.output_grew_at, m.output_grew_note
		FROM media_files m
		JOIN folders f ON f.id = m.folder_id
		WHERE f.canonical_path = ? AND m.present = 1 AND m.probe_error = ''
	`, root)
	if err != nil {
		return nil, fmt.Errorf("load media index: %w", err)
	}
	defer rows.Close()
	index := make(map[string]Video)
	for rows.Next() {
		var video Video
		var modifiedNanos int64
		var grewAt sql.NullInt64
		if err := rows.Scan(
			&video.Path,
			&video.Name,
			&video.Directory,
			&video.Size,
			&video.Duration,
			&video.BytesPerSecond,
			&video.Width,
			&video.Height,
			&video.Codec,
			&video.Bitrate,
			&video.FPS,
			&modifiedNanos,
			&grewAt,
			&video.OutputGrewNote,
		); err != nil {
			return nil, fmt.Errorf("read media index: %w", err)
		}
		video.ModifiedAt = time.Unix(0, modifiedNanos)
		if grewAt.Valid {
			at := time.UnixMilli(grewAt.Int64)
			video.OutputGrewAt = &at
		}
		index[video.Path] = video
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load media index: %w", err)
	}
	return index, nil
}

func (s *libraryStore) saveScan(
	ctx context.Context,
	root string,
	scanPath string,
	recursive bool,
	files []scannedFile,
	probed int,
	reused int,
	warningCount int,
	startedAt time.Time,
) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin indexed scan update: %w", err)
	}
	defer tx.Rollback()
	var folderID int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM folders WHERE canonical_path = ?`, root).Scan(&folderID); err != nil {
		return fmt.Errorf("locate indexed folder: %w", err)
	}

	if recursive {
		if scanPath == "." {
			_, err = tx.ExecContext(ctx, `UPDATE media_files SET present = 0 WHERE folder_id = ?`, folderID)
		} else {
			prefix := escapeLike(scanPath) + "/%"
			_, err = tx.ExecContext(ctx, `UPDATE media_files SET present = 0 WHERE folder_id = ? AND relative_path LIKE ? ESCAPE '\'`, folderID, prefix)
		}
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE media_files SET present = 0 WHERE folder_id = ? AND directory = ?`, folderID, scanPath)
	}
	if err != nil {
		return fmt.Errorf("mark previous media entries missing: %w", err)
	}

	now := time.Now()
	for _, file := range files {
		video := Video{
			Path:       file.Path,
			Name:       file.Name,
			Directory:  file.Directory,
			Size:       file.Size,
			ModifiedAt: file.ModifiedAt,
		}
		lastProbed := any(nil)
		if file.Video != nil {
			video = *file.Video
		}
		if file.Probed {
			lastProbed = now.UnixMilli()
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO media_files(
				folder_id, relative_path, name, directory, extension, size, duration,
				bytes_per_second, width, height, codec, bitrate, fps, modified_at,
				present, probe_error, first_seen_at, last_seen_at, last_probed_at
			) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?)
			ON CONFLICT(folder_id, relative_path) DO UPDATE SET
				name = excluded.name,
				directory = excluded.directory,
				extension = excluded.extension,
				size = excluded.size,
				duration = excluded.duration,
				bytes_per_second = excluded.bytes_per_second,
				width = excluded.width,
				height = excluded.height,
				codec = excluded.codec,
				bitrate = excluded.bitrate,
				fps = excluded.fps,
				modified_at = excluded.modified_at,
				present = 1,
				probe_error = excluded.probe_error,
				output_grew_at = CASE
					WHEN media_files.size = excluded.size AND media_files.modified_at = excluded.modified_at
					THEN media_files.output_grew_at END,
				output_grew_note = CASE
					WHEN media_files.size = excluded.size AND media_files.modified_at = excluded.modified_at
					THEN media_files.output_grew_note ELSE '' END,
				last_seen_at = excluded.last_seen_at,
				last_probed_at = COALESCE(excluded.last_probed_at, media_files.last_probed_at)
		`,
			folderID,
			file.Path,
			file.Name,
			file.Directory,
			file.Extension,
			file.Size,
			video.Duration,
			video.BytesPerSecond,
			video.Width,
			video.Height,
			video.Codec,
			video.Bitrate,
			video.FPS,
			file.ModifiedAt.UnixNano(),
			file.ProbeError,
			now.UnixMilli(),
			now.UnixMilli(),
			lastProbed,
		)
		if err != nil {
			return fmt.Errorf("store indexed media %s: %w", file.Path, err)
		}
	}

	var videoCount int
	var totalBytes int64
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(size), 0)
		FROM media_files
		WHERE folder_id = ? AND present = 1 AND probe_error = ''
	`, folderID).Scan(&videoCount, &totalBytes); err != nil {
		return fmt.Errorf("summarize indexed folder: %w", err)
	}
	recursiveValue := 0
	if recursive {
		recursiveValue = 1
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE folders SET
			last_scanned_at = ?, scan_path = ?, recursive = ?, status = 'ready',
			video_count = ?, total_bytes = ?, updated_at = ?
		WHERE id = ?
	`, now.UnixMilli(), scanPath, recursiveValue, videoCount, totalBytes, now.UnixMilli(), folderID); err != nil {
		return fmt.Errorf("update indexed folder summary: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO scan_runs(
			folder_id, scan_path, recursive, started_at, finished_at,
			discovered_count, probed_count, reused_count, warning_count, status
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, 'completed')
	`, folderID, scanPath, recursiveValue, startedAt.UnixMilli(), now.UnixMilli(), len(files), probed, reused, warningCount); err != nil {
		return fmt.Errorf("record scan run: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit indexed scan: %w", err)
	}
	return nil
}

// markOutputGrew records that compressing a file made it bigger. A later scan
// clears the mark if the file's size or modification time changes.
func (s *libraryStore) markOutputGrew(ctx context.Context, root, relativePath, note string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE media_files SET output_grew_at = ?, output_grew_note = ?
		WHERE folder_id = (SELECT id FROM folders WHERE canonical_path = ?) AND relative_path = ?
	`, time.Now().UnixMilli(), note, root, relativePath)
	if err != nil {
		return fmt.Errorf("mark output grew: %w", err)
	}
	return nil
}

type grownMark struct {
	Root       string
	Path       string
	Size       int64
	ModifiedAt int64
	GrewAt     time.Time
	Note       string
}

// grownMarks lists the "got bigger" marks recorded under every library other
// than root, newest first.
func (s *libraryStore) grownMarks(ctx context.Context, root string) ([]grownMark, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.canonical_path, m.relative_path, m.size, m.modified_at,
		       m.output_grew_at, m.output_grew_note
		FROM media_files m
		JOIN folders f ON f.id = m.folder_id
		WHERE f.canonical_path <> ? AND m.output_grew_at IS NOT NULL
		ORDER BY m.output_grew_at DESC
	`, root)
	if err != nil {
		return nil, fmt.Errorf("load grown marks: %w", err)
	}
	defer rows.Close()
	marks := make([]grownMark, 0)
	for rows.Next() {
		var mark grownMark
		var grewMillis int64
		if err := rows.Scan(&mark.Root, &mark.Path, &mark.Size, &mark.ModifiedAt, &grewMillis, &mark.Note); err != nil {
			return nil, fmt.Errorf("read grown mark: %w", err)
		}
		mark.GrewAt = time.UnixMilli(grewMillis)
		marks = append(marks, mark)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load grown marks: %w", err)
	}
	return marks, nil
}

func escapeLike(value string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return replacer.Replace(value)
}

func (s *libraryStore) markFolderStatus(ctx context.Context, path, status string) error {
	result, err := s.db.ExecContext(ctx, `
		UPDATE folders SET status = ?, updated_at = ? WHERE canonical_path = ?
	`, status, time.Now().UnixMilli(), path)
	if err != nil {
		return fmt.Errorf("update folder status: %w", err)
	}
	if changed, _ := result.RowsAffected(); changed == 0 {
		return errors.New("recent folder not found")
	}
	return nil
}

func (s *libraryStore) savedFilters(ctx context.Context) ([]SavedFilter, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, filters_json, created_at, updated_at
		FROM saved_filters
		ORDER BY name COLLATE NOCASE
	`)
	if err != nil {
		return nil, fmt.Errorf("list saved filters: %w", err)
	}
	defer rows.Close()
	filters := make([]SavedFilter, 0)
	for rows.Next() {
		var item SavedFilter
		var raw string
		var createdMillis, updatedMillis int64
		if err := rows.Scan(&item.ID, &item.Name, &raw, &createdMillis, &updatedMillis); err != nil {
			return nil, fmt.Errorf("read saved filter: %w", err)
		}
		item.Filters = json.RawMessage(raw)
		item.CreatedAt = time.UnixMilli(createdMillis)
		item.UpdatedAt = time.UnixMilli(updatedMillis)
		filters = append(filters, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list saved filters: %w", err)
	}
	return filters, nil
}

func (s *libraryStore) saveFilter(ctx context.Context, name string, filters json.RawMessage) (SavedFilter, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return SavedFilter{}, errors.New("filter name is required")
	}
	if len(name) > 80 {
		return SavedFilter{}, errors.New("filter name must be 80 characters or fewer")
	}
	if len(filters) == 0 || len(filters) > 64*1024 || !json.Valid(filters) {
		return SavedFilter{}, errors.New("filter settings must be valid JSON")
	}
	var object map[string]any
	if err := json.Unmarshal(filters, &object); err != nil || object == nil {
		return SavedFilter{}, errors.New("filter settings must be a JSON object")
	}
	now := time.Now().UnixMilli()
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO saved_filters(name, filters_json, created_at, updated_at)
		VALUES(?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET
			filters_json = excluded.filters_json,
			updated_at = excluded.updated_at
	`, name, string(filters), now, now); err != nil {
		return SavedFilter{}, fmt.Errorf("save filter: %w", err)
	}
	var item SavedFilter
	var raw string
	var createdMillis, updatedMillis int64
	if err := s.db.QueryRowContext(ctx, `
		SELECT id, name, filters_json, created_at, updated_at
		FROM saved_filters WHERE name = ? COLLATE NOCASE
	`, name).Scan(&item.ID, &item.Name, &raw, &createdMillis, &updatedMillis); err != nil {
		return SavedFilter{}, fmt.Errorf("read saved filter: %w", err)
	}
	item.Filters = json.RawMessage(raw)
	item.CreatedAt = time.UnixMilli(createdMillis)
	item.UpdatedAt = time.UnixMilli(updatedMillis)
	return item, nil
}

func (s *libraryStore) deleteFilter(ctx context.Context, id int64) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM saved_filters WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete saved filter: %w", err)
	}
	if changed, _ := result.RowsAffected(); changed == 0 {
		return errors.New("saved filter not found")
	}
	return nil
}

func (s *libraryStore) cachedEstimate(ctx context.Context, key string) (json.RawMessage, bool, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `
		SELECT result_json FROM sample_estimates WHERE cache_key = ?
	`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("load cached estimate: %w", err)
	}
	if !json.Valid([]byte(raw)) {
		return nil, false, errors.New("cached estimate is invalid")
	}
	return json.RawMessage(raw), true, nil
}

func (s *libraryStore) saveEstimate(
	ctx context.Context,
	key string,
	root string,
	relativePath string,
	sourceSize int64,
	modifiedAt time.Time,
	settings json.RawMessage,
	result json.RawMessage,
) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin estimate cache update: %w", err)
	}
	defer tx.Rollback()
	var folderID int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM folders WHERE canonical_path = ?`, root).Scan(&folderID); err != nil {
		return fmt.Errorf("locate estimate folder: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM sample_estimates
		WHERE folder_id = ? AND relative_path = ? AND cache_key <> ?
	`, folderID, relativePath, key); err != nil {
		return fmt.Errorf("remove stale estimates: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO sample_estimates(
			cache_key, folder_id, relative_path, source_size, modified_at,
			settings_json, result_json, created_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(cache_key) DO UPDATE SET
			result_json = excluded.result_json,
			created_at = excluded.created_at
	`, key, folderID, relativePath, sourceSize, modifiedAt.UnixNano(), string(settings), string(result), time.Now().UnixMilli()); err != nil {
		return fmt.Errorf("store estimate: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit estimate cache: %w", err)
	}
	return nil
}

func (s *libraryStore) saveJob(ctx context.Context, root string, job Job) error {
	snapshot, err := json.Marshal(job)
	if err != nil {
		return fmt.Errorf("encode job snapshot: %w", err)
	}
	var folderID int64
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM folders WHERE canonical_path = ?`, root).Scan(&folderID); err != nil {
		return fmt.Errorf("locate job folder: %w", err)
	}
	now := time.Now().UnixMilli()
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO jobs(id, folder_id, status, snapshot_json, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			folder_id = excluded.folder_id,
			status = excluded.status,
			snapshot_json = excluded.snapshot_json,
			updated_at = excluded.updated_at
	`, job.ID, folderID, job.Status, string(snapshot), job.CreatedAt.UnixMilli(), now); err != nil {
		return fmt.Errorf("persist job: %w", err)
	}
	return nil
}

// savedJob is a persisted job with the key of the library its paths belong to.
type savedJob struct {
	Root string
	Job
}

func (s *libraryStore) loadJobs(ctx context.Context) ([]savedJob, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.canonical_path, j.snapshot_json
		FROM jobs j
		JOIN folders f ON f.id = j.folder_id
		ORDER BY j.created_at DESC
	`)
	if err != nil {
		return nil, fmt.Errorf("load jobs: %w", err)
	}
	defer rows.Close()
	jobs := make([]savedJob, 0)
	for rows.Next() {
		var saved savedJob
		var raw string
		if err := rows.Scan(&saved.Root, &raw); err != nil {
			return nil, fmt.Errorf("read persisted job: %w", err)
		}
		if err := json.Unmarshal([]byte(raw), &saved.Job); err != nil {
			return nil, fmt.Errorf("decode persisted job: %w", err)
		}
		jobs = append(jobs, saved)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load jobs: %w", err)
	}
	return jobs, nil
}

func (s *libraryStore) deleteJob(ctx context.Context, jobID string) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM jobs WHERE id = ?`, jobID)
	if err != nil {
		return fmt.Errorf("clear job: %w", err)
	}
	if changed, _ := result.RowsAffected(); changed == 0 {
		return errors.New("job not found")
	}
	return nil
}

func (s *libraryStore) recordTrash(
	ctx context.Context,
	root string,
	jobID string,
	taskID string,
	decision string,
	originalPath string,
	trashedPath string,
) (TrashRecord, error) {
	var folderID int64
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM folders WHERE canonical_path = ?`, root).Scan(&folderID); err != nil {
		return TrashRecord{}, fmt.Errorf("locate trash folder: %w", err)
	}
	movedAt := time.Now()
	result, err := s.db.ExecContext(ctx, `
		INSERT INTO trash_records(
			folder_id, job_id, task_id, decision, original_path,
			trashed_path, status, moved_at
		) VALUES(?, ?, ?, ?, ?, ?, 'trashed', ?)
	`, folderID, jobID, taskID, decision, originalPath, trashedPath, movedAt.UnixMilli())
	if err != nil {
		return TrashRecord{}, fmt.Errorf("record recovery-folder move: %w", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return TrashRecord{}, fmt.Errorf("read recovery record id: %w", err)
	}
	return TrashRecord{
		ID: id, Root: root, JobID: jobID, TaskID: taskID, Decision: decision,
		OriginalPath: originalPath, TrashedPath: trashedPath, Status: "trashed",
		MovedAt: movedAt,
	}, nil
}

// trashRecord loads a recovery record by ID. Its paths belong to the library
// in record.Root, which can differ from the current one.
func (s *libraryStore) trashRecord(ctx context.Context, id int64) (TrashRecord, error) {
	var record TrashRecord
	var movedMillis int64
	var restored sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT r.id, f.canonical_path, r.job_id, r.task_id, r.decision,
		       r.original_path, r.trashed_path, r.status, r.moved_at, r.restored_at
		FROM trash_records r
		JOIN folders f ON f.id = r.folder_id
		WHERE r.id = ?
	`, id).Scan(
		&record.ID,
		&record.Root,
		&record.JobID,
		&record.TaskID,
		&record.Decision,
		&record.OriginalPath,
		&record.TrashedPath,
		&record.Status,
		&movedMillis,
		&restored,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return TrashRecord{}, errors.New("recovery record not found")
	}
	if err != nil {
		return TrashRecord{}, fmt.Errorf("load recovery record: %w", err)
	}
	record.MovedAt = time.UnixMilli(movedMillis)
	if restored.Valid {
		value := time.UnixMilli(restored.Int64)
		record.RestoredAt = &value
	}
	return record, nil
}

func (s *libraryStore) markTrashRestored(ctx context.Context, id int64) error {
	result, err := s.db.ExecContext(ctx, `
		UPDATE trash_records
		SET status = 'restored', restored_at = ?
		WHERE id = ? AND status = 'trashed'
	`, time.Now().UnixMilli(), id)
	if err != nil {
		return fmt.Errorf("record recovery restore: %w", err)
	}
	if changed, _ := result.RowsAffected(); changed == 0 {
		return errors.New("recovery item was already restored")
	}
	return nil
}

func (s *libraryStore) cleanupSettings(ctx context.Context) (CleanupSettings, error) {
	var mode string
	err := s.db.QueryRowContext(ctx, `
		SELECT value FROM app_settings WHERE key = 'cleanup_mode'
	`).Scan(&mode)
	if err != nil {
		return CleanupSettings{}, fmt.Errorf("load cleanup setting: %w", err)
	}
	if mode != cleanupModeRecovery && mode != cleanupModePermanent {
		return CleanupSettings{}, fmt.Errorf("unsupported stored cleanup mode %q", mode)
	}
	return CleanupSettings{Mode: mode}, nil
}

func (s *libraryStore) setCleanupSettings(ctx context.Context, settings CleanupSettings) error {
	if settings.Mode != cleanupModeRecovery && settings.Mode != cleanupModePermanent {
		return errors.New("cleanup mode must be recovery or permanent")
	}
	result, err := s.db.ExecContext(ctx, `
		UPDATE app_settings SET value = ?, updated_at = ?
		WHERE key = 'cleanup_mode'
	`, settings.Mode, time.Now().UnixMilli())
	if err != nil {
		return fmt.Errorf("save cleanup setting: %w", err)
	}
	if changed, _ := result.RowsAffected(); changed == 0 {
		return errors.New("cleanup setting is unavailable")
	}
	return nil
}

func (s *libraryStore) markTrashPurged(ctx context.Context, id int64) error {
	result, err := s.db.ExecContext(ctx, `
		UPDATE trash_records
		SET status = 'purged', restored_at = ?
		WHERE id = ? AND status = 'trashed'
	`, time.Now().UnixMilli(), id)
	if err != nil {
		return fmt.Errorf("record recovery-folder cleanup: %w", err)
	}
	if changed, _ := result.RowsAffected(); changed == 0 {
		return errors.New("recovery item was already restored or removed")
	}
	return nil
}
