package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/opt"
	_ "modernc.org/sqlite"
)

// Importing sign-ins: Hammock's Chrome window uses its own profile, which
// starts signed out. Instead of typing passwords (and verification codes)
// again, copy the sessions this computer's everyday Chrome already has.
//
// Only the listed services are copied: their cookies and their local storage.
// Everything stays on this computer. The copy replaces Hammock's profile.

type ImportedService struct {
	Name    string `json:"name"`
	Cookies int    `json:"cookies"`
	Stored  int    `json:"stored"`
}

type ImportResult struct {
	Profile  string            `json:"profile"`
	Services []ImportedService `json:"services"`
	Note     string            `json:"note,omitempty"`
}

type SourceProfile struct {
	Dir  string `json:"dir"`
	Name string `json:"name"`
}

// sourceDataDir is the everyday browser's data folder. It has to be the same
// browser Hammock launches, because the cookie encryption key belongs to it.
func sourceDataDir(cfg *Config) string {
	if d := os.Getenv("HAMMOCK_CHROME_DATA"); d != "" {
		return d
	}
	exe := cfg.ChromePath
	if exe == "" {
		exe = findChrome()
	}
	return browserDataDir(exe)
}

func readLocalState(dataDir string) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	if b, err := os.ReadFile(filepath.Join(dataDir, "Local State")); err == nil {
		_ = json.Unmarshal(b, &out)
	}
	return out
}

// listSourceProfiles returns the browser's profiles and the one last used.
func listSourceProfiles(dataDir string) (profiles []SourceProfile, lastUsed string) {
	var prof struct {
		LastUsed  string `json:"last_used"`
		InfoCache map[string]struct {
			Name string `json:"name"`
		} `json:"info_cache"`
	}
	_ = json.Unmarshal(readLocalState(dataDir)["profile"], &prof)
	for dir, info := range prof.InfoCache {
		if st, err := os.Stat(filepath.Join(dataDir, dir)); err == nil && st.IsDir() {
			name := info.Name
			if name == "" {
				name = dir
			}
			profiles = append(profiles, SourceProfile{dir, name})
		}
	}
	if len(profiles) == 0 {
		if st, err := os.Stat(filepath.Join(dataDir, "Default")); err == nil && st.IsDir() {
			profiles = append(profiles, SourceProfile{"Default", "Default"})
		}
	}
	lastUsed = prof.LastUsed
	if lastUsed == "" && len(profiles) > 0 {
		lastUsed = profiles[0].Dir
	}
	return profiles, lastUsed
}

func hostMatches(host string, domains []string) bool {
	host = strings.TrimPrefix(strings.ToLower(host), ".")
	for _, d := range domains {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

var errBrowserOpen = errors.New("Chrome is using its sign-ins right now. Close every Chrome window on the PC and try again.")

// importSignIns builds a fresh Hammock profile holding only the services'
// sessions from the given browser profile ("" means the last used one).
func importSignIns(cfg *Config, rules *Rules, profile string) (ImportResult, error) {
	var res ImportResult
	src := sourceDataDir(cfg)
	profiles, lastUsed := listSourceProfiles(src)
	if len(profiles) == 0 {
		return res, errors.New("Chrome has no profile on this computer yet, so there are no sign-ins to copy.")
	}
	if profile == "" {
		profile = lastUsed
	}
	ok := false
	for _, p := range profiles {
		if p.Dir == profile {
			ok, res.Profile = true, p.Name
		}
	}
	if !ok {
		return res, fmt.Errorf("Chrome has no profile called %q.", profile)
	}
	srcProfile := filepath.Join(src, profile)

	type svcDomains struct {
		name    string
		domains []string
	}
	var svcs []svcDomains
	var all []string
	for _, s := range rules.Services {
		if len(s.Domains) > 0 {
			svcs = append(svcs, svcDomains{s.Name, s.Domains})
			all = append(all, s.Domains...)
		}
	}

	fresh := cfg.ProfileDir + ".importing"
	_ = os.RemoveAll(fresh)
	defer os.RemoveAll(fresh)
	if err := os.MkdirAll(filepath.Join(fresh, "Default"), 0o700); err != nil {
		return res, err
	}

	// The key that decrypts the cookies (Windows keeps it in Local State).
	if key, ok := readLocalState(src)["os_crypt"]; ok {
		b, _ := json.Marshal(map[string]json.RawMessage{"os_crypt": key})
		if err := os.WriteFile(filepath.Join(fresh, "Local State"), b, 0o600); err != nil {
			return res, err
		}
	}

	// Cookies: copy the database, then delete every site that isn't ours.
	rel := filepath.Join("Network", "Cookies")
	if _, err := os.Stat(filepath.Join(srcProfile, rel)); err != nil {
		rel = "Cookies"
	}
	dstCookies := filepath.Join(fresh, "Default", rel)
	if err := copyFile(filepath.Join(srcProfile, rel), dstCookies); err != nil {
		if os.IsNotExist(err) {
			return res, errors.New("That Chrome profile has no saved sign-ins.")
		}
		return res, errBrowserOpen
	}
	for _, suffix := range []string{"-journal", "-wal"} {
		_ = copyFile(filepath.Join(srcProfile, rel)+suffix, dstCookies+suffix)
	}
	cookieCounts, err := filterCookies(dstCookies, all, func(host string) int {
		for i, s := range svcs {
			if hostMatches(host, s.domains) {
				return i
			}
		}
		return -1
	}, len(svcs))
	if err != nil {
		return res, fmt.Errorf("Couldn't read Chrome's sign-ins (%v). Close every Chrome window on the PC and try again.", err)
	}

	// Local storage: some services keep their session there instead.
	storeCounts := make([]int, len(svcs))
	srcLS := filepath.Join(srcProfile, "Local Storage", "leveldb")
	if _, err := os.Stat(srcLS); err == nil {
		err := filterLocalStorage(srcLS, filepath.Join(fresh, "Default", "Local Storage", "leveldb"), cfg.ProfileDir+".ls-copy", func(host string) int {
			for i, s := range svcs {
				if hostMatches(host, s.domains) {
					return i
				}
			}
			return -1
		}, storeCounts)
		if err != nil {
			log.Printf("import: local storage skipped: %v", err)
			_ = os.RemoveAll(filepath.Join(fresh, "Default", "Local Storage"))
			res.Note = "Some saved data couldn't be read, so a service or two may still ask you to sign in."
		}
	}

	for i, s := range svcs {
		res.Services = append(res.Services, ImportedService{s.name, cookieCounts[i], storeCounts[i]})
	}
	if err := os.RemoveAll(cfg.ProfileDir); err != nil {
		return res, err
	}
	if err := os.Rename(fresh, cfg.ProfileDir); err != nil {
		return res, err
	}
	log.Printf("import: copied sign-ins from Chrome profile %q: %+v", res.Profile, res.Services)
	return res, nil
}

func filterCookies(path string, domains []string, which func(host string) int, n int) ([]int, error) {
	counts := make([]int, n)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return counts, err
	}
	defer db.Close()
	var conds []string
	var args []any
	for _, d := range domains {
		conds = append(conds, "host_key = ? OR host_key = ? OR host_key LIKE ?")
		args = append(args, d, "."+d, "%."+d)
	}
	if len(conds) == 0 {
		conds = []string{"0"}
	}
	if _, err := db.Exec("DELETE FROM cookies WHERE NOT ("+strings.Join(conds, " OR ")+")", args...); err != nil {
		return counts, err
	}
	rows, err := db.Query("SELECT host_key FROM cookies")
	if err != nil {
		return counts, err
	}
	for rows.Next() {
		var host string
		if rows.Scan(&host) == nil {
			if i := which(host); i >= 0 {
				counts[i]++
			}
		}
	}
	rows.Close()
	_, err = db.Exec("VACUUM") // drop the deleted sites' bytes from the file
	return counts, err
}

// storageHost extracts the site from a Chrome local-storage key. Keys look
// like "_https://www.site.com\x00\x01name" and "META:https://www.site.com".
func storageHost(key []byte) (string, bool) {
	s := string(key)
	switch {
	case strings.HasPrefix(s, "_"):
		s = s[1:]
		if i := strings.IndexByte(s, 0); i >= 0 {
			s = s[:i]
		}
	case strings.HasPrefix(s, "METAACCESS:"):
		s = s[len("METAACCESS:"):]
	case strings.HasPrefix(s, "META:"):
		s = s[len("META:"):]
	default:
		return "", false
	}
	if i := strings.IndexByte(s, '^'); i >= 0 { // third-party partition suffix
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		return "", false
	}
	return u.Hostname(), true
}

func filterLocalStorage(src, dst, scratch string, which func(host string) int, counts []int) error {
	// Work on a copy: the browser may have the original open.
	_ = os.RemoveAll(scratch)
	defer os.RemoveAll(scratch)
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || e.Name() == "LOCK" {
			continue
		}
		if err := copyFile(filepath.Join(src, e.Name()), filepath.Join(scratch, e.Name())); err != nil {
			return err
		}
	}
	in, err := leveldb.OpenFile(scratch, &opt.Options{ErrorIfMissing: true})
	if err != nil {
		in, err = leveldb.RecoverFile(scratch, nil)
		if err != nil {
			return err
		}
	}
	defer in.Close()
	out, err := leveldb.OpenFile(dst, nil)
	if err != nil {
		return err
	}
	defer out.Close()
	it := in.NewIterator(nil, nil)
	defer it.Release()
	for it.Next() {
		key := it.Key()
		keep := string(key) == "VERSION"
		if host, ok := storageHost(key); ok {
			if i := which(host); i >= 0 {
				keep = true
				if key[0] == '_' {
					counts[i]++
				}
			}
		}
		if keep {
			if err := out.Put(append([]byte{}, key...), append([]byte{}, it.Value()...), nil); err != nil {
				return err
			}
		}
	}
	return it.Error()
}
