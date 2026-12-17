package datadir

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gotobot/internal/media"
)

// RewriteFile records one text file whose absolute paths were rebased.
type RewriteFile struct {
	Path         string `json:"path"`
	Replacements int    `json:"replacements"`
	SHA256       string `json:"sha256"`
}

// RewriteReport is the observable result of a path rebase.
type RewriteReport struct {
	Schema  int           `json:"schema"`
	State   string        `json:"state"`
	OldRoot string        `json:"old_root"`
	NewRoot string        `json:"new_root"`
	DryRun  bool          `json:"dry_run"`
	Changed int           `json:"changed"`
	Files   []RewriteFile `json:"files,omitempty"`
	Errors  []string      `json:"errors,omitempty"`
}

var rewriteExtensions = map[string]bool{
	".json": true, ".jsonl": true, ".yaml": true, ".yml": true,
	".toml": true, ".txt": true, ".conf": true, ".ini": true,
	".env": true, ".cookies": true,
}

// RewritePathReferences rebases absolute path references inside configuration,
// credential and state text files. Media binaries are never rewritten.
func RewritePathReferences(root, oldRoot, newRoot string, dryRun bool) (RewriteReport, error) {
	report := RewriteReport{Schema: SchemaVersion, OldRoot: oldRoot, NewRoot: newRoot, DryRun: dryRun}
	if root == "" || oldRoot == "" || newRoot == "" {
		return report, errors.New("root, old root and new root are required")
	}
	if samePath(oldRoot, newRoot) {
		report.State = "complete"
		return report, nil
	}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			report.Errors = append(report.Errors, err.Error())
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			name := strings.ToLower(entry.Name())
			if name == "backups" || name == "media" || name == "logs" || name == "cache" || name == "tmp" || name == migrationDirName {
				return filepath.SkipDir
			}
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		category := classifyDataPath("gotobot", filepath.ToSlash(rel))
		if category != CategoryConfig && category != CategoryState && category != CategoryCredentials {
			return nil
		}
		if !rewriteExtensions[strings.ToLower(filepath.Ext(path))] {
			return nil
		}
		replacements, sum, changed, rewriteErr := rewriteFileInPlace(path, oldRoot, newRoot, dryRun)
		if rewriteErr != nil {
			report.Errors = append(report.Errors, rel+": "+rewriteErr.Error())
			return nil
		}
		if changed {
			report.Changed++
			report.Files = append(report.Files, RewriteFile{Path: filepath.ToSlash(rel), Replacements: replacements, SHA256: sum})
		}
		return nil
	})
	if err != nil {
		return report, err
	}
	sort.Slice(report.Files, func(i, j int) bool { return report.Files[i].Path < report.Files[j].Path })
	if len(report.Errors) > 0 {
		report.State = "partial"
		return report, errors.New("path rewrite completed with errors")
	}
	if dryRun {
		report.State = "dry-run"
	} else {
		report.State = "complete"
	}
	return report, nil
}

func rewriteFileInPlace(path, oldRoot, newRoot string, dryRun bool) (int, string, bool, error) {
	return rewriteFileInPlaceForService(path, oldRoot, newRoot, "gotobot", dryRun)
}

func rewriteFileInPlaceForService(path, oldRoot, newRoot, service string, dryRun bool) (int, string, bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, "", false, err
	}
	if !info.Mode().IsRegular() {
		return 0, "", false, errors.New("not a regular file")
	}
	variants := pathVariants(servicePathPairs(oldRoot, newRoot, service))
	hash := sha256.New()
	replacements := 0
	unchanged := errors.New("path references unchanged")
	transform := func(staged *os.File) error {
		source, err := os.Open(path)
		if err != nil {
			return err
		}
		defer source.Close()
		replacements, err = rewritePathStream(io.MultiWriter(staged, hash), source, variants)
		if err != nil {
			return err
		}
		if replacements == 0 {
			return unchanged
		}
		if _, err := source.Seek(0, io.SeekStart); err != nil {
			return err
		}
		if _, err := staged.Seek(0, io.SeekStart); err != nil {
			return err
		}
		return validateRewritten(path, source, staged)
	}
	if dryRun {
		staged, err := os.CreateTemp("", ".gotorelay-rewrite-*")
		if err != nil {
			return 0, "", false, err
		}
		defer os.Remove(staged.Name())
		defer staged.Close()
		err = transform(staged)
		if err != nil && !errors.Is(err, unchanged) {
			return 0, "", false, err
		}
	} else {
		err = writeAtomic(path, info.Mode().Perm(), transform)
	}
	if err != nil && !errors.Is(err, unchanged) {
		return 0, "", false, err
	}
	return replacements, hex.EncodeToString(hash.Sum(nil)), replacements != 0, nil
}

// rewritePathStream retains enough lookahead for a path and its closing boundary,
// including matches split across reads. Variants are ordered longest first.
func rewritePathStream(dst io.Writer, src io.Reader, variants []rootVariant) (int, error) {
	if len(variants) == 0 {
		_, err := io.Copy(dst, src)
		return 0, err
	}
	lookahead := len(variants[0].old) + 1
	reader := bufio.NewReaderSize(src, max(64<<10, lookahead))
	writer := bufio.NewWriterSize(dst, 64<<10)
	var starts [256]bool
	for _, variant := range variants {
		starts[variant.old[0]] = true
	}
	replacements := 0
	for {
		chunk, err := reader.Peek(lookahead)
		if err != nil && !errors.Is(err, io.EOF) {
			return replacements, err
		}
		if len(chunk) == 0 {
			return replacements, writer.Flush()
		}
		skip := 0
		for skip < len(chunk) && !starts[chunk[skip]] {
			skip++
		}
		if skip > 0 {
			if _, err := writer.Write(chunk[:skip]); err != nil {
				return replacements, err
			}
			_, _ = reader.Discard(skip)
			continue
		}
		consumed := 1
		text := chunk[:1]
		for _, variant := range variants {
			end := len(variant.old)
			if bytes.HasPrefix(chunk, []byte(variant.old)) && (len(chunk) == end || pathBoundary(chunk[end])) {
				consumed = end
				text = []byte(variant.new)
				replacements++
				break
			}
		}
		if _, err := writer.Write(text); err != nil {
			return replacements, err
		}
		_, _ = reader.Discard(consumed)
	}
}

type rootVariant struct {
	old string
	new string
}

type pathPair struct {
	old string
	new string
}

// servicePathPairs maps legacy subdirectories to their unified destinations.
// Specific subdirectory pairs are longer than the bare root, so the scanner
// applies them first.
func servicePathPairs(oldRoot, newRoot, service string) []pathPair {
	oldRoot = filepath.Clean(oldRoot)
	newRoot = filepath.Clean(newRoot)
	switch normalizeService(service) {
	case "monitor":
		return []pathPair{{old: oldRoot, new: filepath.Join(newRoot, "monitor")}}
	case "showroom":
		return []pathPair{
			{old: filepath.Join(oldRoot, "config"), new: filepath.Join(newRoot, "showroom")},
			{old: oldRoot, new: filepath.Join(newRoot, "showroom")},
		}
	case "streamlink":
		return []pathPair{{old: oldRoot, new: filepath.Join(newRoot, "streamlink")}}
	}
	pairs := []pathPair{
		{old: filepath.Join(oldRoot, "temp"), new: filepath.Join(newRoot, "tmp")},
		{old: filepath.Join(oldRoot, "downloads"), new: filepath.Join(newRoot, "media", "downloads")},
		{old: filepath.Join(oldRoot, "collector-media"), new: filepath.Join(newRoot, "media", "collector")},
		{old: filepath.Join(oldRoot, "state", "ops-credentials"), new: filepath.Join(newRoot, "credentials", "ops")},
		{old: filepath.Join(oldRoot, "recordings"), new: filepath.Join(newRoot, "media", "recordings")},
		{old: oldRoot, new: newRoot},
	}
	return pairs
}

func pathVariants(pairs []pathPair) []rootVariant {
	set := map[string]string{}
	add := func(oldValue, newValue string) {
		oldValue = strings.TrimSpace(oldValue)
		newValue = strings.TrimSpace(newValue)
		if oldValue == "" || newValue == "" || oldValue == "." || oldValue == string(filepath.Separator) {
			return
		}
		set[oldValue] = newValue
		if strings.HasSuffix(oldValue, string(filepath.Separator)) {
			set[strings.TrimRight(oldValue, string(filepath.Separator))] = strings.TrimRight(newValue, string(filepath.Separator))
		}
	}
	for _, pair := range pairs {
		cleanedOld := filepath.Clean(pair.old)
		cleanedNew := filepath.Clean(pair.new)
		add(cleanedOld, cleanedNew)
		add(filepath.ToSlash(cleanedOld), filepath.ToSlash(cleanedNew))
		if runtimeIsWindows() {
			add(strings.ReplaceAll(cleanedOld, "/", `\`), strings.ReplaceAll(cleanedNew, "/", `\`))
			add(strings.ReplaceAll(cleanedOld, `\`, "/"), strings.ReplaceAll(cleanedNew, `\`, "/"))
			// JSON escapes every backslash, so a ledger path is stored as
			// "C:\\Users\\...". Match and replace that escaped form too.
			add(strings.ReplaceAll(cleanedOld, `\`, `\\`), strings.ReplaceAll(cleanedNew, `\`, `\\`))
			add(strings.ToLower(cleanedOld), strings.ToLower(cleanedNew))
		}
	}
	variants := make([]rootVariant, 0, len(set))
	for oldValue, newValue := range set {
		variants = append(variants, rootVariant{old: oldValue, new: newValue})
	}
	sort.Slice(variants, func(i, j int) bool {
		if len(variants[i].old) != len(variants[j].old) {
			return len(variants[i].old) > len(variants[j].old)
		}
		return variants[i].old < variants[j].old
	})
	return variants
}

func pathBoundary(char byte) bool {
	switch char {
	case '/', '\\', '"', '\'', ' ', '\t', '\r', '\n', ',', ']', '}', ')', ':', ';', '=', '?', '&', '|':
		return true
	}
	return false
}

func validateRewritten(path string, original, rewritten io.Reader) error {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".json":
		if validJSONDocument(original) && !validJSONDocument(rewritten) {
			return errors.New("path rewrite produced invalid JSON")
		}
	case ".jsonl":
		reader := bufio.NewReader(rewritten)
		for number := 1; ; number++ {
			line, err := reader.ReadBytes('\n')
			line = bytes.TrimSpace(line)
			if len(line) > 0 && !json.Valid(line) {
				return fmt.Errorf("path rewrite produced invalid JSON at line %d", number)
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func validJSONDocument(reader io.Reader) bool {
	decoder := media.NewRecordDecoder(reader)
	decoder.UseNumber()
	token, err := decoder.Token()
	if err != nil {
		return false
	}
	if token == json.Delim('[') || token == json.Delim('{') {
		depth := 1
		for depth > 0 {
			token, err := decoder.Token()
			if err != nil {
				return false
			}
			switch token {
			case json.Delim('['), json.Delim('{'):
				depth++
			case json.Delim(']'), json.Delim('}'):
				depth--
			}
		}
	}
	_, err = decoder.Token()
	return errors.Is(err, io.EOF)
}

// expectedRestoredHash computes the hash a restored file should have after an
// optional cross-root path rebase, without modifying it.
func expectedRestoredHash(path, oldRoot, newRoot, service string, rewrite bool) (string, error) {
	if !rewrite {
		return fileSHA256(path)
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := rewritePathStream(hash, file, pathVariants(servicePathPairs(oldRoot, newRoot, service))); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
