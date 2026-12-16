// Package sqlite opens the local SQLite database, applies migrations and handles backups.
package sqlite

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/vietnguyen87/v-agents/migrations"
)

// Open creates the parent directory (0700), opens the database with WAL journaling,
// a busy timeout and foreign keys, then applies pending migrations.
func Open(path string) (*gorm.DB, error) {
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
	}
	dsn := path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger:  logger.Default.LogMode(logger.Silent),
		NowFunc: func() time.Time { return time.Now().UTC() },
	})
	if err != nil {
		return nil, err
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	// One writer at a time avoids SQLITE_BUSY storms; WAL still allows concurrent readers.
	sqlDB.SetMaxOpenConns(1)
	if path != ":memory:" {
		_ = os.Chmod(path, 0o600)
	}
	if err := Migrate(db); err != nil {
		return nil, err
	}
	return db, nil
}

// Migrate applies every embedded NNNN_*.sql file whose version is not yet recorded.
func Migrate(db *gorm.DB) error {
	if err := db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at DATETIME NOT NULL)`).Error; err != nil {
		return err
	}
	names, err := fs.Glob(migrations.Files, "*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, name := range names {
		version, err := strconv.Atoi(strings.SplitN(name, "_", 2)[0])
		if err != nil {
			return fmt.Errorf("migration %s: name must start with a number", name)
		}
		var count int64
		db.Table("schema_migrations").Where("version = ?", version).Count(&count)
		if count > 0 {
			continue
		}
		body, err := migrations.Files.ReadFile(name)
		if err != nil {
			return err
		}
		err = db.Transaction(func(tx *gorm.DB) error {
			for _, stmt := range splitStatements(string(body)) {
				if err := tx.Exec(stmt).Error; err != nil {
					return fmt.Errorf("migration %s: %w", name, err)
				}
			}
			return tx.Exec(`INSERT INTO schema_migrations(version, name, applied_at) VALUES (?, ?, ?)`, version, name, time.Now().UTC()).Error
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// splitStatements splits a migration on semicolons at line ends, dropping comments.
func splitStatements(sql string) []string {
	var out []string
	var cur strings.Builder
	for _, line := range strings.Split(sql, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "--") {
			continue
		}
		cur.WriteString(line)
		cur.WriteString("\n")
		if strings.HasSuffix(trimmed, ";") {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	if s := strings.TrimSpace(cur.String()); s != "" {
		out = append(out, s)
	}
	return out
}

// SchemaVersion returns the highest applied migration version.
func SchemaVersion(db *gorm.DB) int {
	var v int
	db.Raw(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&v)
	return v
}

// Backup writes a consistent copy of the live database to dest using VACUUM INTO.
func Backup(db *gorm.DB, dest string) error {
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("backup target %s already exists", dest)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	if err := db.Exec(`VACUUM INTO ?`, dest).Error; err != nil {
		return err
	}
	return os.Chmod(dest, 0o600)
}

// Restore replaces dbPath with src after checking src's integrity. The daemon must
// be stopped; the previous database is kept next to it with a timestamp suffix.
func Restore(src, dbPath string) error {
	check, err := gorm.Open(sqlite.Open(src), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return err
	}
	var result string
	check.Raw(`PRAGMA integrity_check`).Scan(&result)
	if c, err := check.DB(); err == nil {
		c.Close()
	}
	if result != "ok" {
		return fmt.Errorf("backup %s failed integrity check: %s", src, result)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dbPath); err == nil {
		keep := dbPath + ".before-restore-" + time.Now().UTC().Format("20060102T150405")
		if err := os.Rename(dbPath, keep); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Remove(dbPath + suffix)
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return err
	}
	return os.WriteFile(dbPath, data, 0o600)
}
