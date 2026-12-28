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
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/spf13/cobra"
)

const invitesPath = "/api/tenants/invites"

type inviteSummaryItem struct {
	ID              string `json:"id"`
	Tenant          string `json:"tenant,omitempty"`
	NewTenant       bool   `json:"newTenant,omitempty"`
	BudgetPerDayUSD string `json:"budgetPerDayUSD,omitempty"`
	Role            string `json:"role"`
	MaxUses         int    `json:"maxUses"`
	Uses            int    `json:"uses"`
	ExpiresAt       string `json:"expiresAt"`
	Revoked         bool   `json:"revoked,omitempty"`
	Expired         bool   `json:"expired,omitempty"`
	Exhausted       bool   `json:"exhausted,omitempty"`
	CreatedBy       string `json:"createdBy,omitempty"`
	CreatedAt       string `json:"createdAt"`
}

func newTenantCommand(s *settings) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "tenant",
		Short: "Manage tenant onboarding and invites (UI API)",
	}
	cmd.PersistentFlags().StringVar(&s.ui, "ui-endpoint", "",
		"UI API base URL (default: $AOCTL_UI_ENDPOINT or "+defaultUIEndpoint+")")

	invite := &cobra.Command{
		Use:   "invite",
		Short: "Create, list, and revoke self-service tenant invite links",
	}
	invite.AddCommand(newInviteCreateCmd(s), newInviteListCmd(s), newInviteRevokeCmd(s))
	cmd.AddCommand(invite)
	return cmd
}

func newInviteCreateCmd(s *settings) *cobra.Command {
	var tenant, role, expiresIn, budget string
	var newTenant bool
	var maxUses int

	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a single-use or multi-use tenant invite link",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			payload := map[string]any{
				"tenant":          tenant,
				"newTenant":       newTenant,
				"budgetPerDayUSD": budget,
				"role":            role,
				"expiresIn":       expiresIn,
				"maxUses":         maxUses,
			}
			var resp struct {
				Invite inviteSummaryItem `json:"invite"`
				Token  string            `json:"token"`
				URL    string            `json:"url"`
			}
			err := s.client().uiJSON(
				context.Background(), http.MethodPost, invitesPath, payload, &resp, http.StatusCreated,
			)
			if err != nil {
				return err
			}
			fullURL := strings.TrimRight(s.client().uiBase(), "/") + resp.URL
			return s.render(resp, func(w io.Writer) error {
				_, _ = fmt.Fprintf(w, "Invite %s created (role: %s, expires: %s)\n",
					resp.Invite.ID, resp.Invite.Role, resp.Invite.ExpiresAt)
				_, _ = fmt.Fprintf(w, "Share this one-time link:\n  %s\n", fullURL)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&tenant, "tenant", "", "existing TenantConfig name to invite into")
	cmd.Flags().BoolVar(&newTenant, "new-tenant", false, "provision a new personal workspace when claimed")
	cmd.Flags().StringVar(&role, "role", "", "role to grant: admin, builder, runner, or viewer")
	cmd.Flags().StringVar(&expiresIn, "expires", "24h", "invite lifetime (e.g. 24h, 72h)")
	cmd.Flags().IntVar(&maxUses, "max-uses", 1, "maximum number of times this invite can be claimed")
	cmd.Flags().StringVar(&budget, "budget-per-day", "", "daily USD budget cap for a new personal tenant (e.g. 5.00)")
	return cmd
}

func newInviteListCmd(s *settings) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List tenant invites (metadata only, never tokens)",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			var resp struct {
				Invites []inviteSummaryItem `json:"invites"`
			}
			if err := s.client().uiCall(context.Background(), http.MethodGet, invitesPath, http.StatusOK, &resp); err != nil {
				return err
			}
			return s.render(resp.Invites, func(w io.Writer) error {
				if len(resp.Invites) == 0 {
					_, _ = fmt.Fprintln(w, "No tenant invites found.")
					return nil
				}
				tw := newTableWriter().header("ID", "TARGET", "ROLE", "USES", "STATUS", "EXPIRES")
				for _, inv := range resp.Invites {
					target := inv.Tenant
					if inv.NewTenant {
						target = "(new personal)"
					}
					status := "active"
					switch {
					case inv.Revoked:
						status = "revoked"
					case inv.Expired:
						status = "expired"
					case inv.Exhausted:
						status = "used"
					}
					tw.row(inv.ID, target, inv.Role, fmt.Sprintf("%d/%d", inv.Uses, inv.MaxUses), status, inv.ExpiresAt)
				}
				return tw.render(w)
			})
		},
	}
}

func newInviteRevokeCmd(s *settings) *cobra.Command {
	return &cobra.Command{
		Use:   "revoke <id>",
		Short: "Revoke an unused tenant invite",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			var resp map[string]string
			path := invitesPath + "/" + url.PathEscape(args[0])
			if err := s.client().uiCall(context.Background(), http.MethodDelete, path, http.StatusOK, &resp); err != nil {
				return err
			}
			return s.render(resp, func(w io.Writer) error {
				_, _ = fmt.Fprintf(w, "Revoked invite %s\n", args[0])
				return nil
			})
		},
	}
}
