package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"foxesslocal/internal/backup"
	"foxesslocal/internal/config"
)

// backupRun implements `foxess-local backup [-config FILE] OUT`.
// It may run while the service is up: the database is copied with
// VACUUM INTO, so the archive is consistent.
func backupRun(args []string) int {
	fs := flag.NewFlagSet("backup", flag.ExitOnError)
	cfgPath := fs.String("config", config.DefaultPath(), "config file")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: foxess-local backup [-config FILE] OUT")
		return exitUsage
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitRunFailed
	}
	if err := backup.Backup(cfg, *cfgPath, fs.Arg(0), appVersion()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitRunFailed
	}
	return 0
}

func restoreRun(args []string) int {
	fs := flag.NewFlagSet("restore", flag.ExitOnError)
	cfgPath := fs.String("config", config.DefaultPath(), "config file")
	force := fs.Bool("force", false, "replace existing data, keeping the replaced files aside under a timestamped name")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: foxess-local restore [-config FILE] [-force] IN")
		return exitUsage
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitRunFailed
	}
	if err := backup.Restore(cfg, *cfgPath, fs.Arg(0), *force, time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitRunFailed
	}
	return 0
}
