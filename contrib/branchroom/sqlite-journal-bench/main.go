// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Command sqlite-journal-bench compares SQLite's WAL and DELETE journal modes under the server's own
// connection settings, with people reading pages while something is being saved.
// Put -dir on the disk the site uses, /tmp is often memory: go run ./contrib/branchroom/sqlite-journal-bench -dir .
package main

import (
	"database/sql"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"gitea.dev/models/db"
	"gitea.dev/modules/setting"
)

var (
	dir      = flag.String("dir", ".", "directory for the scratch database")
	readers  = flag.Int("readers", 8, "goroutines reading without a pause")
	writers  = flag.Int("writers", 2, "goroutines saving")
	writeGap = flag.Duration("write-gap", 10*time.Millisecond, "pause of a writer between two saves")
	duration = flag.Duration("duration", 10*time.Second, "length of one round")
	rounds   = flag.Int("rounds", 5, "rounds per mode, the modes take turns")
	rows     = flag.Int("rows", 50000, "rows in the table")
)

type result struct{ reads, writes []time.Duration }

func main() {
	flag.Parse()
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	modes := []string{"DELETE", "WAL"}
	results := map[string][]result{}
	fmt.Fprintf(os.Stdout, "%d readers, %d writers every %s, %d rows, %s x %d rounds\n", *readers, *writers, *writeGap, *rows, *duration, *rounds)
	for range *rounds {
		for _, mode := range modes {
			r, err := round(mode)
			if err != nil {
				return fmt.Errorf("%s: %w", mode, err)
			}
			results[mode] = append(results[mode], r)
		}
		slices.Reverse(modes)
	}
	slices.Sort(modes)
	fmt.Fprintf(os.Stdout, "%-7s %10s %9s %9s %9s %9s %10s %9s %9s\n", "mode", "reads/s", "read p50", "p95", "p99", "worst", "saves/s", "save p50", "p95")
	for _, mode := range modes {
		var all result
		var perRound []string
		for _, r := range results[mode] {
			all.reads, all.writes = append(all.reads, r.reads...), append(all.writes, r.writes...)
			perRound = append(perRound, fmt.Sprintf("%.0f", float64(len(r.reads))/duration.Seconds()))
		}
		slices.Sort(all.reads)
		slices.Sort(all.writes)
		seconds := duration.Seconds() * float64(*rounds)
		fmt.Fprintf(os.Stdout, "%-7s %10.0f %9s %9s %9s %9s %10.0f %9s %9s\n", mode,
			float64(len(all.reads))/seconds, at(all.reads, 0.5), at(all.reads, 0.95), at(all.reads, 0.99), at(all.reads, 1),
			float64(len(all.writes))/seconds, at(all.writes, 0.5), at(all.writes, 0.95))
		fmt.Fprintf(os.Stdout, "        reads/s per round: %s\n", strings.Join(perRound, " "))
	}
	return nil
}

func at(sorted []time.Duration, quantile float64) string {
	if len(sorted) == 0 {
		return "-"
	}
	return sorted[int(quantile*float64(len(sorted)-1))].Round(10 * time.Microsecond).String()
}

func round(mode string) (result, error) {
	scratch, err := os.MkdirTemp(*dir, "sqlite-journal-bench-")
	if err != nil {
		return result{}, err
	}
	defer os.RemoveAll(scratch)
	engine, err := open(filepath.Join(scratch, "bench.db"), mode)
	if err != nil {
		return result{}, err
	}
	defer engine.Close()

	var mu sync.Mutex
	var total result
	var firstErr error
	stop := time.Now().Add(*duration)
	var wg sync.WaitGroup
	worker := func(work func() error, gap time.Duration, into *[]time.Duration) {
		wg.Go(func() {
			var took []time.Duration
			var err error
			for err == nil && time.Now().Before(stop) {
				start := time.Now()
				if err = work(); err == nil {
					took = append(took, time.Since(start))
				}
				time.Sleep(gap)
			}
			mu.Lock()
			defer mu.Unlock()
			*into = append(*into, took...)
			if firstErr == nil {
				firstErr = err
			}
		})
	}
	for range *readers {
		worker(func() error { return read(engine) }, 0, &total.reads)
	}
	for range *writers {
		worker(func() error { return save(engine) }, *writeGap, &total.writes)
	}
	wg.Wait()
	return total, firstErr
}

func open(path, mode string) (*sql.DB, error) {
	driver, conn, err := db.ConnStr(db.ConnOptions{
		Type: "sqlite3", SQLitePath: path, SQLiteBusyTimeout: setting.DefaultSQLiteBusyTimeout, SQLiteJournalMode: mode,
	})
	if err != nil {
		return nil, err
	}
	engine, err := sql.Open(driver, conn)
	if err != nil {
		return nil, err
	}
	engine.SetMaxIdleConns(2) // the server's default
	var active string
	if err := engine.QueryRow("PRAGMA journal_mode").Scan(&active); err != nil {
		return nil, err
	}
	if !strings.EqualFold(active, mode) {
		return nil, fmt.Errorf("the database uses %s", active)
	}
	for _, statement := range []string{
		"CREATE TABLE item (id INTEGER PRIMARY KEY, repo_id INTEGER, title TEXT, content TEXT, updated INTEGER)",
		"CREATE INDEX item_repo ON item (repo_id, updated)",
		fmt.Sprintf(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < %d)
			INSERT INTO item SELECT i, i %% 500, 'title ' || i, hex(randomblob(400)), i FROM n`, *rows),
	} {
		if _, err := engine.Exec(statement); err != nil {
			return nil, err
		}
	}
	return engine, nil
}

// read is a list of one repository, like opening an issue list
func read(engine *sql.DB) error {
	rows, err := engine.Query("SELECT id, title, content FROM item WHERE repo_id = ? ORDER BY updated DESC LIMIT 20", rand.IntN(500))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var title, content string
		if err := rows.Scan(&id, &title, &content); err != nil {
			return err
		}
	}
	return rows.Err()
}

// save is one short transaction, like posting a comment or storing a job's state
func save(engine *sql.DB) error {
	tx, err := engine.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UnixNano()
	if _, err := tx.Exec("UPDATE item SET updated = ? WHERE id = ?", now, 1+rand.IntN(*rows)); err != nil {
		return err
	}
	if _, err := tx.Exec("INSERT INTO item (repo_id, title, content, updated) VALUES (?, 'new', hex(randomblob(400)), ?)", rand.IntN(500), now); err != nil {
		return err
	}
	return tx.Commit()
}
