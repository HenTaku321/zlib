package cli

import (
	"fmt"
	"strings"

	"github.com/heartleo/zlib/internal/config"
	"github.com/spf13/cobra"
)

func loginAccount(name string) (string, error) {
	if name == "" {
		return config.ActiveAccount()
	}
	return name, config.ValidateAccount(name)
}

type accountList struct {
	Active string   `json:"active"`
	Saved  []string `json:"saved"`
}

func savedAccounts() (accountList, error) {
	name, err := config.ActiveAccount()
	if err != nil {
		return accountList{}, err
	}
	names, err := config.ListAccounts()
	return accountList{Active: name, Saved: names}, err
}

func accountText() (string, error) {
	list, err := savedAccounts()
	if err != nil {
		return "", err
	}
	saved := strings.Join(list.Saved, "\n  ")
	if saved == "" {
		saved = "(none)"
	}
	return "Active: " + list.Active + "\nSaved logins:\n  " + saved, nil
}

func init() {
	accounts := &cobra.Command{Use: "account", Short: "Manage local logins by alias"}
	accounts.AddCommand(&cobra.Command{Use: "list", Short: "Show saved aliases and the active account", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		out, err := accountText()
		if err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), out)
		return nil
	}}, &cobra.Command{Use: "use NAME", Short: "Select a saved login for CLI, TUI and MCP calls", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if err := config.UseAccount(args[0]); err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), "Active:", args[0])
		return nil
	}}, &cobra.Command{Use: "remove NAME", Short: "Remove a local login without deleting queued requests", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ok, err := config.RemoveAccount(args[0])
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("no saved login for that account")
		}
		fmt.Fprintln(cmd.OutOrStdout(), "Removed:", args[0])
		return nil
	}}, &cobra.Command{Use: "quota [NAME]", Short: "Check one account's quota without switching", Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		var name string
		if len(args) > 0 {
			name = args[0]
		}
		name, err := loginAccount(name)
		if err != nil {
			return err
		}
		s, err := config.LoadAccount(name)
		if err != nil {
			return errNotLoggedIn
		}
		c, err := accountClient(name, s)
		if err != nil {
			return err
		}
		defer c.CloseIdleConnections()
		profile, err := c.GetProfileContext(cmd.Context())
		if err != nil {
			return err
		}
		if profile.QuotaKnown {
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %d/%d remaining\n", name, profile.DailyRemaining, profile.DailyAllowed)
		} else {
			fmt.Fprintln(cmd.OutOrStdout(), name+": quota unknown")
		}
		return nil
	}})
	rootCmd.AddCommand(accounts)
}
