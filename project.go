package main

import (
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type projectRef struct{ key, name string }

func (p projectRef) isGit() bool { return strings.HasPrefix(p.key, "git:") }

func repoSessionFolders(ctx context.Context, db *sql.DB, project projectRef) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT cwd FROM sessions WHERE parent_id IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	folders := make([]string, 0)
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var cwd string
		if err := rows.Scan(&cwd); err != nil {
			return nil, err
		}
		if resolveProject(cwd).key == project.key {
			folders = append(folders, cwd)
		}
	}
	return folders, rows.Err()
}

func folderProject(cwd string) projectRef {
	return projectRef{"dir:" + filepath.Clean(cwd), filepath.Base(cwd)}
}

// Resolve local repository identities without a Git subprocess or network access.
func resolveProject(cwd string) projectRef {
	for dir := filepath.Clean(cwd); filepath.IsAbs(dir); dir = filepath.Dir(dir) {
		marker := filepath.Join(dir, ".git")
		if info, err := os.Stat(marker); err == nil {
			if info.IsDir() {
				return gitProject(marker, filepath.Base(dir))
			}
			if info.Mode().IsRegular() {
				if gitDir, ok := strings.CutPrefix(readGitPointer(marker), "gitdir:"); ok {
					gitDir = relativeTo(dir, strings.TrimSpace(gitDir))
					if common := readGitPointer(filepath.Join(gitDir, "commondir")); common != "" {
						common = relativeTo(gitDir, common)
						name := filepath.Base(common)
						if name == ".git" {
							return gitProject(common, filepath.Base(filepath.Dir(common)))
						}
						return gitProject(common, strings.TrimSuffix(name, ".git"))
					}
					return gitProject(gitDir, filepath.Base(dir))
				}
			}
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	return folderProject(cwd)
}

func gitProject(gitDir, name string) projectRef {
	if resolved, err := filepath.EvalSymlinks(gitDir); err == nil {
		gitDir = resolved
	}
	return projectRef{"git:" + gitDir, name}
}

func relativeTo(base, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(base, path)
}

func readGitPointer(path string) string {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return ""
	}
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	value, err := io.ReadAll(io.LimitReader(file, 4096))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(value))
}
