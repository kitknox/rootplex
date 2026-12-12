// Package login implements a local, root-only gateway to per-account servers.
package login

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"syscall"
)

type account struct {
	name, home string
	creds      syscall.Credential
}
type policy struct {
	fallback string
	accounts map[string]account
}

var validName = regexp.MustCompile("^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,63}$")

// Require explicit unprivileged identities. Never inherit the gateway's
// supplementary groups, environment or effective user.
func lookup(name string) (account, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return account{}, err
	}
	if u.Username != name || !filepath.IsAbs(u.HomeDir) || filepath.Clean(u.HomeDir) == "/" {
		return account{}, fmt.Errorf("invalid account %q", name)
	}
	groups, err := u.GroupIds()
	if err != nil {
		return account{}, err
	}
	a := account{name: name, home: u.HomeDir}
	for i, id := range append([]string{u.Uid, u.Gid}, groups...) {
		n, err := strconv.ParseUint(id, 10, 32)
		if err != nil || n == 0 || n >= 1<<31 {
			return account{}, fmt.Errorf("invalid or privileged identity for %q", name)
		}
		switch i {
		case 0:
			a.creds.Uid = uint32(n)
		case 1:
			a.creds.Gid = uint32(n)
		default:
			a.creds.Groups = append(a.creds.Groups, uint32(n))
		}
	}
	slices.Sort(a.creds.Groups)
	return a, nil
}

// Use the token API so duplicate account names cannot silently replace a rule.
func fields(d *json.Decoder, visit func(string) error) error {
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return errors.New("expected JSON object")
	}
	seen := map[string]bool{}
	for d.More() {
		token, err := d.Token()
		if err != nil {
			return err
		}
		name, ok := token.(string)
		if !ok || seen[name] {
			return fmt.Errorf("invalid or duplicate key %q", name)
		}
		seen[name] = true
		if err = visit(name); err != nil {
			return err
		}
	}
	if token, err := d.Token(); err != nil || token != json.Delim('}') {
		return errors.New("expected end of object")
	}
	return nil
}

func parsePolicy(r io.Reader, resolve func(string) (account, error)) (*policy, error) {
	d := json.NewDecoder(r)
	p := &policy{accounts: map[string]account{}}
	hasAccounts := false
	err := fields(d, func(k string) error {
		switch k {
		case "default":
			if err := d.Decode(&p.fallback); err != nil || !validName.MatchString(p.fallback) {
				return errors.New("invalid default account alias")
			}
			return nil
		case "accounts":
			hasAccounts = true
			return fields(d, func(alias string) error {
				var name string
				if err := d.Decode(&name); err != nil || !validName.MatchString(name) || !validName.MatchString(alias) {
					return fmt.Errorf("invalid account mapping %q", alias)
				}
				a, err := resolve(name)
				if err != nil {
					return err
				}
				p.accounts[alias] = a
				return nil
			})
		default:
			return fmt.Errorf("unknown accounts field %q", k)
		}
	})
	if err != nil {
		return nil, err
	}
	if _, err = d.Token(); err != io.EOF || !hasAccounts {
		return nil, errors.New("expected one accounts object")
	}
	if _, ok := p.accounts[p.fallback]; p.fallback != "" && !ok {
		return nil, errors.New("default must name an allowed account")
	}
	return p, nil
}

// Check every directory in the resolved path. No untrusted account may
// replace the policy, executable, or a socket in the gateway's runtime.
func trustedDir(path string) error {
	if !filepath.IsAbs(path) || path != filepath.Clean(path) {
		return errors.New("expected a clean absolute directory path")
	}
	for {
		fi, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !fi.IsDir() || fi.Sys().(*syscall.Stat_t).Uid != 0 || fi.Mode().Perm()&0022 != 0 {
			return fmt.Errorf("unsafe directory %s", path)
		}
		if path == "/" {
			return nil
		}
		path = filepath.Dir(path)
	}
}

func trustedFile(path string) error {
	if err := trustedDir(filepath.Dir(path)); err != nil {
		return err
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() || fi.Sys().(*syscall.Stat_t).Uid != 0 || fi.Mode().Perm()&0022 != 0 || fi.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		return fmt.Errorf("unsafe file %s", path)
	}
	return nil
}

func load(path string) (*policy, error) {
	if err := trustedFile(path); err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() > 1<<20 {
		return nil, errors.New("cannot read accounts file or file exceeds 1 MiB")
	}
	return parsePolicy(f, lookup)
}
