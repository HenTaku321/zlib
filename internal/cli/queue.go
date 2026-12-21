package cli

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/heartleo/zlib/internal/config"
	"github.com/heartleo/zlib/internal/zlib"
	"github.com/spf13/cobra"
)

// Bind an alias to the login that queued the books, including across logout
// and re-login. Don't store cookies, raw account IDs or signed file URLs.
func queueOwner(s config.Session) (string, error) {
	id := s.Cookies["remix_userid"]
	if id == "" {
		return "", errNotLoggedIn
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(id))), nil
}

func enqueue(item config.QueueItem) (string, error) {
	if err := item.Validate(); err != nil {
		return "", err
	}
	name, s, err := config.LoadActiveSession()
	if err != nil {
		return "", errNotLoggedIn
	}
	owner, err := queueOwner(s)
	if err != nil {
		return "", err
	}
	err = config.UpdateQueue(name, func(q *config.Queue) error {
		if q.Owner != "" && q.Owner != owner {
			return errQueueOwner
		}
		q.Owner = owner
		if !slices.Contains(q.Items, item) {
			q.Items = append(q.Items, item)
		}
		return nil
	})
	return name, err
}

var errQueueOwner = errors.New("queue belongs to a different login; restore the original account or remove its pending items in the terminal")

func queueText() (string, error) {
	name, err := config.ActiveAccount()
	if err != nil {
		return "", err
	}
	q, err := config.LoadQueue(name)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%s: %d pending", name, len(q.Items))
	for _, item := range q.Items {
		fmt.Fprintf(&out, "\n%s  %s", item.ID, bookCell(tildePath(item.Dir)))
	}
	return out.String(), nil
}

func removeQueued(name, id, dir string) error {
	return config.UpdateQueue(name, func(q *config.Queue) error {
		index := -1
		for i, item := range q.Items {
			if item.ID == id && (dir == "" || item.Dir == dir) {
				if index != -1 {
					return errors.New("multiple destinations; specify --dir")
				}
				index = i
			}
		}
		if index < 0 {
			return errors.New("book not found in this queue")
		}
		q.Items = slices.Delete(q.Items, index, index+1)
		return nil
	})
}

type queueResult struct {
	Error   string   `json:"error,omitempty"`
	Account string   `json:"account"`
	Saved   []string `json:"saved"`
	Paused  bool     `json:"paused" jsonschema:"True if the account has no downloads remaining. Run again after quota returns."`
}

type queueRunner struct {
	// A separate client per item keeps the session fresh during a long wait.
	client   func(string, config.Session) (*zlib.Client, error)
	checkDir func(string) (string, error)
	wait     func(context.Context) error
}

// Process one item per transaction, never sleeping with the queue locked.
// Pin the active alias at invocation, and stop rather than following a switch.
func (runner queueRunner) run(ctx context.Context) (queueResult, error) {
	name, err := config.ActiveAccount()
	if err != nil {
		return queueResult{}, err
	}
	result := queueResult{Account: name, Saved: []string{}}
	for {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		result.Paused = false
		var saved string
		err = config.UpdateQueue(name, func(q *config.Queue) error {
			if len(q.Items) == 0 {
				return nil
			}
			item := q.Items[0]
			if _, err := runner.checkDir(item.Dir); err != nil {
				return err
			}
			active, s, err := config.LoadActiveSession()
			if err != nil {
				return errNotLoggedIn
			}
			if active != name {
				return errors.New("active account changed; stopped queue")
			}
			owner, err := queueOwner(s)
			if err != nil {
				return err
			}
			if q.Owner != owner {
				return errQueueOwner
			}
			c, err := runner.client(name, s)
			if err != nil {
				return err
			}
			defer c.CloseIdleConnections()
			profile, err := c.GetProfileContext(ctx)
			if err != nil {
				return err
			}
			if profile.ID != "" && profile.ID != s.Cookies["remix_userid"] {
				return errQueueOwner
			}
			if profile.QuotaKnown && profile.DailyRemaining == 0 {
				result.Paused = true
				return nil
			}
			book, err := c.FetchBookContext(ctx, item.ID)
			if err != nil {
				return err
			}
			if book.DownloadURL == "" {
				return errors.New("no download URL for queued book")
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			dir, err := runner.checkDir(item.Dir)
			if err != nil {
				return err
			}
			if dir != item.Dir {
				return errors.New("queue destination changed; remove and re-add this book")
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			if checked, err := runner.checkDir(dir); err != nil || checked != dir {
				return errors.New("queue destination changed; check the directory")
			}
			dl, err := c.DownloadWithContext(ctx, book.DownloadURL, dir, nil)
			if err != nil {
				return err
			}
			_, _ = embedDownloadISBN(dl.FilePath, book)
			saved = dl.FilePath
			q.Items = q.Items[1:]
			return nil
		})
		if saved != "" {
			result.Saved = append(result.Saved, saved)
		}
		if err != nil {
			return result, err
		}
		if result.Paused && runner.wait != nil {
			if err := runner.wait(ctx); err != nil {
				return result, err
			}
			continue
		}
		if saved == "" {
			return result, nil
		}
	}
}

func init() {
	queue := &cobra.Command{Use: "queue", Short: "Manage the active account's manual download queue"}
	add := &cobra.Command{Use: "add ID:HASH", Short: "Queue a book without downloading", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		dir, err := destDirFlag(cmd)
		if err != nil {
			return err
		}
		dir, err = resolveQueueDir(dir)
		if err != nil {
			return err
		}
		name, err := enqueue(config.QueueItem{ID: args[0], Dir: dir})
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Queued for %s: %s\n", name, args[0])
		return nil
	}}
	addDestDirFlag(add)
	list := &cobra.Command{Use: "list", Short: "Show pending downloads", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		out, err := queueText()
		if err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), out)
		return nil
	}}
	remove := &cobra.Command{Use: "remove ID:HASH", Short: "Remove a pending request, not a file", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		name, err := config.ActiveAccount()
		if err != nil {
			return err
		}
		var dir string
		if cmd.Flags().Changed("dir") {
			dir, err = destDirFlag(cmd)
			if err != nil {
				return err
			}
			dir, err = filepath.Abs(dir)
			if err != nil {
				return err
			}
		}
		return removeQueued(name, args[0], dir)
	}}
	remove.Flags().StringP("dir", "d", "", "Destination shown in queue list, if the same book is queued twice")
	run := &cobra.Command{Use: "run", Short: "Download pending books until the queue is empty, paused or an error occurs", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
		defer stop()
		runner := queueRunner{client: accountClient, checkDir: resolveQueueDir}
		if wait, _ := cmd.Flags().GetBool("wait"); wait {
			runner.wait = func(ctx context.Context) error {
				fmt.Fprintln(cmd.ErrOrStderr(), "Quota exhausted. Waiting 15 minutes in the foreground (Ctrl+C to stop).")
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(15 * time.Minute):
					return nil
				}
			}
		}
		result, err := runner.run(ctx)
		for _, path := range result.Saved {
			fmt.Fprintln(cmd.OutOrStdout(), "Saved:", bookCell(path))
		}
		if err != nil {
			return err
		}
		if result.Paused {
			fmt.Fprintln(cmd.OutOrStdout(), "Quota exhausted; queue paused. Run again after quota returns.")
		} else {
			fmt.Fprintln(cmd.OutOrStdout(), "Queue empty.")
		}
		return nil
	}}
	run.Flags().Bool("wait", false, "Wait for quota in this process only; check every 15 minutes while pending")
	queue.AddCommand(add, list, remove, run)
	rootCmd.AddCommand(queue)
}
