package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/gofrs/flock"
)

// Queue stores book references, never download URLs or login material.
// Owner distinguishes different users who happen to reuse a local alias.
type Queue struct {
	Owner string      `json:"owner"`
	Items []QueueItem `json:"items"`
}

type QueueItem struct {
	ID  string `json:"id"`
	Dir string `json:"dir"`
}

var queuedBookID = regexp.MustCompile("^[0-9]{1,32}:[A-Za-z0-9_-]{1,128}$")

func (item QueueItem) Validate() error {
	if !queuedBookID.MatchString(item.ID) {
		return errors.New("expected a book reference in id:hash format")
	}
	if !filepath.IsAbs(item.Dir) || filepath.Clean(item.Dir) != item.Dir {
		return errors.New("expected an absolute queue directory")
	}
	return nil
}

func queueFile(name string) (string, error) {
	if err := ValidateAccount(name); err != nil {
		return "", err
	}
	return file(filepath.Join("queues", "queue-"+name+".json"))
}

func LoadQueue(name string) (Queue, error) {
	path, err := queueFile(name)
	if err != nil {
		return Queue{}, err
	}
	data, err := readFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Queue{Items: []QueueItem{}}, nil
	}
	if err != nil {
		return Queue{}, err
	}
	var q Queue
	if err := json.Unmarshal(data, &q); err != nil {
		return Queue{}, err
	}
	if q.Owner == "" || len(q.Items) == 0 {
		return Queue{}, errors.New("invalid download queue")
	}
	for _, item := range q.Items {
		if err := item.Validate(); err != nil {
			return Queue{}, err
		}
	}
	return q, nil
}

// UpdateQueue serializes CLI and MCP writers, including the actual download.
// Readers see either snapshot. Returning an error leaves all items pending.
func UpdateQueue(name string, change func(*Queue) error) error {
	path, err := queueFile(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	lock := flock.New(path+".lock", flock.SetPermissions(0600))
	ok, err := lock.TryLock()
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("the queue for %s is busy", name)
	}
	defer lock.Close()
	q, err := LoadQueue(name)
	if err != nil {
		return err
	}
	old := slices.Clone(q.Items)
	if err := change(&q); err != nil {
		return err
	}
	if slices.Equal(old, q.Items) {
		return nil
	}
	if len(q.Items) == 0 {
		return removeFile(path)
	}
	if q.Owner == "" {
		return errors.New("missing queue owner")
	}
	for _, item := range q.Items {
		if err := item.Validate(); err != nil {
			return err
		}
	}
	data, err := json.MarshalIndent(q, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, data)
}
