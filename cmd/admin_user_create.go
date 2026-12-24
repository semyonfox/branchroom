// Copyright 2023 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	audit_model "gitea.dev/models/audit"
	auth_model "gitea.dev/models/auth"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/auth/password"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"

	"github.com/mattn/go-isatty"
	"github.com/urfave/cli/v3"
)

func microcmdUserCreate() *cli.Command {
	return &cli.Command{
		Name:   "create",
		Usage:  "Create a new user in database",
		Action: runCreateUser,
		MutuallyExclusiveFlags: []cli.MutuallyExclusiveFlags{
			{
				Flags: [][]cli.Flag{
					{
						&cli.StringFlag{
							Name:  "name",
							Usage: "Username. DEPRECATED: use username instead",
						},
						&cli.StringFlag{
							Name:  "username",
							Usage: "Username",
						},
					},
				},
				Required: true,
			},
		},
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:  "user-type",
				Usage: "Set user's type: User or Bot",
				Value: "User",
			},
			&cli.StringFlag{
				Name:  "password",
				Usage: "User password",
			},
			&cli.BoolFlag{
				Name:  "password-stdin",
				Usage: "Read a single password from a pipe or file",
			},
			&cli.StringFlag{
				Name:  "password-file",
				Usage: "Read user password from file or stdin '-'",
			},
			&cli.StringFlag{
				Name:     "email",
				Usage:    "User email address",
				Required: true,
			},
			&cli.BoolFlag{
				Name:  "admin",
				Usage: "User is an admin",
			},
			&cli.BoolFlag{
				Name:  "random-password",
				Usage: "Generate a random password for the user",
			},
			&cli.BoolFlag{
				Name:        "must-change-password",
				Usage:       "User must change password after initial login, defaults to true for all users except the first one (can be disabled by --must-change-password=false)",
				HideDefault: true,
			},
			&cli.IntFlag{
				Name:  "random-password-length",
				Usage: "Length of the random password to be generated",
				Value: 12,
			},
			&cli.BoolFlag{
				Name:  "access-token",
				Usage: "Generate access token for the user",
			},
			&cli.StringFlag{
				Name:  "access-token-name",
				Usage: `Name of the generated access token`,
				Value: "gitea-admin",
			},
			&cli.StringFlag{
				Name:  "access-token-scopes",
				Usage: `Scopes of the generated access token, comma separated. Examples: "all", "public-only,read:issue", "write:repository,write:user"`,
				Value: "all",
			},
			&cli.StringFlag{
				Name:  "access-token-agent",
				Usage: "Name of the agent that uses the generated access token, required for bot accounts",
			},
			&cli.StringFlag{
				Name:  "access-token-responsible",
				Usage: "Username of the person responsible for the agent, required for bot accounts",
			},
			&cli.BoolFlag{
				Name:  "restricted",
				Usage: "Make a restricted user account",
			},
			&cli.StringFlag{
				Name:  "fullname",
				Usage: `The full, human-readable name of the user`,
			},
		},
	}
}

func readPasswordStdin(c *cli.Command) (string, error) {
	if file, ok := c.Reader.(*os.File); ok && isatty.IsTerminal(file.Fd()) {
		return "", errors.New("--password-stdin requires a pipe or file")
	}
	// the sign-in form accepts up to 255 characters, allow a final CRLF
	const maxChars = 255
	data, err := io.ReadAll(io.LimitReader(c.Reader, maxChars*utf8.UTFMax+3))
	if err != nil {
		return "", fmt.Errorf("readPasswordStdin: %w", err)
	}
	pw := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	if strings.ContainsAny(pw, "\r\n\x00") || !utf8.ValidString(pw) || utf8.RuneCountInString(pw) > maxChars {
		return "", errors.New("--password-stdin needs one line of at most 255 characters")
	}
	if pw == "" || len(pw) < setting.MinPasswordLength || !password.IsComplexEnough(pw) {
		return "", errors.New("password does not meet the minimum length or complexity requirements")
	}
	return pw, nil
}

func runCreateUser(ctx context.Context, c *cli.Command) error {
	// this command highly depends on the many setting options (create org, visibility, etc.), so it must have a full setting load first
	// duplicate setting loading should be safe at the moment, but it should be refactored & improved in the future.
	setting.LoadSettings()

	userType, err := parseUserTypeFlag(c.String("user-type"))
	if err != nil {
		return err
	}

	var username string
	if c.IsSet("username") {
		username = c.String("username")
	} else {
		username = c.String("name")
		_, _ = fmt.Fprintf(c.ErrWriter, "--name flag is deprecated. Use --username instead.\n")
	}

	var passwords []string
	pw, has, err := cliReadSecret(c, "password-file", "password")
	if err != nil {
		return err
	} else if has {
		passwords = append(passwords, pw)
	}
	if c.IsSet("random-password") {
		pw, err = password.Generate(c.Int("random-password-length"))
		if err != nil {
			return err
		}
		passwords = append(passwords, pw)
	}
	if c.Bool("password-stdin") {
		pw, err = readPasswordStdin(c)
		if err != nil {
			return err
		}
		passwords = append(passwords, pw)
	}

	if userType == user_model.UserTypeIndividual {
		if len(passwords) != 1 {
			return errors.New("must set exactly one of --password, --password-file, --password-stdin or --random-password")
		}
	} else {
		// Some other commands like "change-password" also only support regular user accounts.
		// It needs to clarify the "password" behavior for bot users in the future.
		// At the moment, we do not allow setting password for bot users.
		if len(passwords) != 0 {
			return errors.New("password can only be set for user accounts")
		}
	}

	if !setting.IsInTesting {
		// FIXME: need to refactor the "initDB" related code later
		// it doesn't make sense to call it in (almost) every command action function
		if err := initDB(ctx); err != nil {
			return err
		}
	}

	isAdmin := c.Bool("admin")
	// Only local, existing, regular users should be forced to update their password. Bot users for example are non-interactive
	mustChangePassword := userType == user_model.UserTypeIndividual
	if c.IsSet("must-change-password") {
		if userType != user_model.UserTypeIndividual {
			return errors.New("must-change-password flag can only be set for user accounts")
		}
		// if the flag is set, use the value provided by the user
		mustChangePassword = c.Bool("must-change-password")
	} else if userType == user_model.UserTypeIndividual {
		// check whether there are users in the database
		hasUserRecord, err := db.IsTableNotEmpty(&user_model.User{})
		if err != nil {
			return fmt.Errorf("IsTableNotEmpty: %w", err)
		}
		if !hasUserRecord {
			// if this is the first one being created, don't force to change password (keep the old behavior)
			mustChangePassword = false
		}
	}

	restricted := optional.None[bool]()

	if c.IsSet("restricted") {
		restricted = optional.Some(c.Bool("restricted"))
	}

	// default user visibility in app.ini
	visibility := setting.Service.DefaultUserVisibilityMode

	u := &user_model.User{
		Name:               username,
		Email:              c.String("email"),
		IsAdmin:            isAdmin,
		Type:               userType,
		Passwd:             util.OptionalArg(passwords),
		MustChangePassword: mustChangePassword,
		Visibility:         visibility,
		FullName:           c.String("fullname"),
	}

	overwriteDefault := &user_model.CreateUserOverwriteOptions{
		IsActive:     optional.Some(true),
		IsRestricted: restricted,
	}

	if c.IsSet("random-password") {
		cprintf(c, "generated random password is '%s'\n", util.OptionalArg(passwords))
	}

	var accessTokenName string
	var accessTokenScope auth_model.AccessTokenScope
	accessTokenAgent := agentIdentityFromFlags(c.String("access-token-agent"), c.String("access-token-responsible"))
	if c.IsSet("access-token") {
		accessTokenName = strings.TrimSpace(c.String("access-token-name"))
		if accessTokenName == "" {
			return errors.New("access-token-name cannot be empty")
		}
		var err error
		accessTokenScope, err = auth_model.AccessTokenScope(c.String("access-token-scopes")).Normalize()
		if err != nil {
			return fmt.Errorf("invalid access token scope provided: %w", err)
		}
		if !accessTokenScope.HasPermissionScope() {
			return errors.New("access token does not have any permission")
		}
		if userType == user_model.UserTypeBot {
			if accessTokenAgent == nil || accessTokenAgent.Sponsor == "" {
				return errors.New("a token for a bot account needs access-token-agent and access-token-responsible")
			}
			if _, err := user_model.GetUserByName(ctx, accessTokenAgent.Sponsor); err != nil {
				return err
			}
		}
		if err := branchroom_model.ValidateAgentIdentity(accessTokenAgent); err != nil {
			return err
		}
	} else if c.IsSet("access-token-name") || c.IsSet("access-token-scopes") {
		return errors.New("access-token-name and access-token-scopes flags are only valid when access-token flag is set")
	}

	// arguments should be prepared before creating the user & access token, in case there is anything wrong

	// create the user
	if err := user_model.CreateUser(ctx, u, &user_model.Meta{}, overwriteDefault); err != nil {
		return fmt.Errorf("CreateUser: %w", err)
	}
	audit.Record(ctx, audit_model.UserCreate, u)
	cprintf(c, "New user '%s' has been successfully created!\n", username)

	// create the access token
	if accessTokenScope != "" {
		t := &auth_model.AccessToken{Name: accessTokenName, UID: u.ID, Scope: accessTokenScope, AgentIdentity: accessTokenAgent}
		if err := auth_model.NewAccessToken(ctx, t); err != nil {
			return err
		}
		audit.Record(ctx, audit_model.UserAccessTokenAdd, u, "token", t.Name, "token_scope", t.Scope)
		cprintf(c, "Access token was successfully created... %s\n", t.Token)
	}
	return nil
}
