package config

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// The original session remains in place. The Web UI, which has its own
// preferences and library, continues to use it independently of the CLI.
const DefaultAccount = "default"

var accountPattern = regexp.MustCompile("^[a-z0-9][a-z0-9_-]{0,31}$")

func ValidateAccount(name string) error {
	if !accountPattern.MatchString(name) {
		return errors.New("use 1-32 lowercase letters, digits, '-' or '_' for the account name, starting with a letter or digit")
	}
	return nil
}

func accountFile(name string) (string, error) {
	if err := ValidateAccount(name); err != nil {
		return "", err
	}
	if name == DefaultAccount {
		return file("session.json")
	}
	return file("session-" + name + ".json")
}

func ActiveAccount() (string, error) {
	path, err := file("active-account")
	if err != nil {
		return "", err
	}
	data, err := readFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return DefaultAccount, nil
	}
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(string(data))
	if err := ValidateAccount(name); err != nil {
		return "", fmt.Errorf("invalid active account: %w", err)
	}
	return name, nil
}

func LoadActiveSession() (string, Session, error) {
	name, err := ActiveAccount()
	if err != nil {
		return "", Session{}, err
	}
	s, err := LoadAccount(name)
	return name, s, err
}

func UseAccount(name string) error {
	s, err := LoadAccount(name)
	if errors.Is(err, os.ErrNotExist) || err == nil && len(s.Cookies) == 0 {
		return errors.New("no saved login for that account")
	}
	if err != nil {
		return err
	}
	return selectAccount(name)
}

func selectAccount(name string) error {
	path, err := file("active-account")
	if err != nil {
		return err
	}
	if name == DefaultAccount {
		err = removeFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return writeFileAtomic(path, []byte(name+"\n"))
}

// SaveLogin publishes the selection only after the new session is durable.
func SaveLogin(name string, s Session) error {
	if err := SaveAccount(name, s); err != nil {
		return err
	}
	return selectAccount(name)
}

// ListAccounts lists aliases only. Never parse or return the session contents.
func ListAccounts() ([]string, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	names := []string{}
	if errors.Is(err, os.ErrNotExist) {
		return names, nil
	}
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		if e.Name() == "session.json" {
			names = append(names, DefaultAccount)
			continue
		}
		alias, ok := strings.CutPrefix(e.Name(), "session-")
		if !ok {
			continue
		}
		if alias, ok = strings.CutSuffix(alias, ".json"); ok && alias != DefaultAccount && ValidateAccount(alias) == nil {
			names = append(names, alias)
		}
	}
	return names, nil
}
