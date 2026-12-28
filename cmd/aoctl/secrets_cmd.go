/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

const secretsPath = "/api/secrets"

type secretSummary struct {
	Name         string   `json:"name"`
	Namespace    string   `json:"namespace"`
	Keys         []string `json:"keys"`
	UpdatedAt    string   `json:"updatedAt,omitempty"`
	UpdatedBy    string   `json:"updatedBy,omitempty"`
	ReferencedBy []string `json:"referencedBy,omitempty"`
}

func (c *Client) uiJSON(ctx context.Context, method, path string, body any, out any, want ...int) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.uiBase()+path, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.tokenAuth(req)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if !slices.Contains(want, resp.StatusCode) {
		return fmt.Errorf("server returned %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

func newSecretsCommand(s *settings) *cobra.Command {
	var ns string
	cmd := &cobra.Command{
		Use:   "secrets",
		Short: "Manage write-only tenant secrets (UI API)",
		Long: "List, set, and delete UI-managed Secrets in your tenant namespace without kubectl or Git.\n" +
			"Secret values are write-only and are never returned by the API.",
	}
	cmd.PersistentFlags().StringVar(&s.ui, "ui-endpoint", "",
		"UI API base URL (default: $AOCTL_UI_ENDPOINT or "+defaultUIEndpoint+")")
	cmd.PersistentFlags().StringVarP(&ns, "namespace", "n", "", "namespace (required for set/delete)")

	cmd.AddCommand(newSecretsListCmd(s, &ns), newSecretsSetCmd(s, &ns), newSecretsDeleteCmd(s, &ns))
	return cmd
}

func newSecretsListCmd(s *settings, ns *string) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List managed secrets (metadata only, never values)",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			path := secretsPath
			if *ns != "" {
				path += "?namespace=" + url.QueryEscape(*ns)
			}
			var resp struct {
				Secrets []secretSummary `json:"secrets"`
			}
			if err := s.client().uiCall(context.Background(), http.MethodGet, path, http.StatusOK, &resp); err != nil {
				return err
			}
			return s.render(resp.Secrets, func(w io.Writer) error {
				if len(resp.Secrets) == 0 {
					_, _ = fmt.Fprintln(w, "No managed secrets found.")
					return nil
				}
				tw := newTableWriter().header("NAME", "NAMESPACE", "KEYS", "REFERENCED BY", "UPDATED")
				for _, sec := range resp.Secrets {
					tw.row(sec.Name, sec.Namespace, strings.Join(sec.Keys, ","),
						strings.Join(sec.ReferencedBy, ","), sec.UpdatedAt)
				}
				return tw.render(w)
			})
		},
	}
}

func newSecretsSetCmd(s *settings, ns *string) *cobra.Command {
	var key, fromFile string
	var replace bool
	cmd := &cobra.Command{
		Use:   "set <name>",
		Short: "Create or update a key in a managed tenant secret",
		Long: "Create or rotate a key in a managed tenant secret. Reads the secret value from --from-file,\n" +
			"piped stdin, or a hidden terminal prompt (never passed as a CLI flag).",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if *ns == "" {
				return errors.New("--namespace (-n) is required")
			}
			val, err := readSecretValue(s, cmd.InOrStdin(), fromFile, key)
			if err != nil {
				return err
			}
			path := fmt.Sprintf("%s/%s/%s", secretsPath, url.PathEscape(*ns), url.PathEscape(args[0]))
			payload := map[string]any{"data": map[string]string{key: val}, "replace": replace}
			var out secretSummary
			err = s.client().uiJSON(context.Background(), http.MethodPut, path, payload, &out,
				http.StatusOK, http.StatusCreated)
			if err != nil {
				return err
			}
			return s.render(out, func(w io.Writer) error {
				_, _ = fmt.Fprintf(w, "Secret %s/%s saved (keys: %s)\n",
					out.Namespace, out.Name, strings.Join(out.Keys, ", "))
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&key, "key", "api-key", "secret data key name")
	cmd.Flags().StringVar(&fromFile, "from-file", "", "read secret value from file")
	cmd.Flags().BoolVar(&replace, "replace", false, "replace all keys in the secret instead of merging")
	return cmd
}

func newSecretsDeleteCmd(s *settings, ns *string) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete a managed tenant secret",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if *ns == "" {
				return errors.New("--namespace (-n) is required")
			}
			path := fmt.Sprintf("%s/%s/%s", secretsPath, url.PathEscape(*ns), url.PathEscape(args[0]))
			var out map[string]string
			if err := s.client().uiCall(context.Background(), http.MethodDelete, path, http.StatusOK, &out); err != nil {
				return err
			}
			return s.render(out, func(w io.Writer) error {
				_, _ = fmt.Fprintf(w, "Deleted secret %s/%s\n", *ns, args[0])
				return nil
			})
		},
	}
}

func readSecretValue(s *settings, in io.Reader, fromFile, key string) (string, error) {
	if fromFile != "" {
		b, err := os.ReadFile(fromFile)
		if err != nil {
			return "", err
		}
		v := strings.TrimRight(string(b), "\r\n")
		if v == "" {
			return "", errors.New("secret file is empty")
		}
		return v, nil
	}
	if s.isTerminal != nil && s.isTerminal() && s.readPassword != nil {
		_, _ = fmt.Fprintf(s.errw, "Enter value for %s: ", key)
		b, err := s.readPassword(int(os.Stdin.Fd()))
		_, _ = fmt.Fprintln(s.errw)
		if err != nil {
			return "", err
		}
		v := strings.TrimRight(string(b), "\r\n")
		if v == "" {
			return "", errors.New("secret value must not be empty")
		}
		return v, nil
	}
	b, err := io.ReadAll(io.LimitReader(in, 1<<20))
	if err != nil {
		return "", err
	}
	v := strings.TrimRight(string(b), "\r\n")
	if v == "" {
		return "", errors.New("no secret value provided (pipe stdin, pass --from-file, or run in a terminal)")
	}
	return v, nil
}
