# Sharing encrypted dotenv files with SOPS and age

Use SOPS when your team needs to keep an encrypted dotenv file in Git.
With [Branchroom environments](environments.md), the server stores the values
and controls access. With SOPS, Git stores ciphertext and each age recipient
controls their own key.

## Set up recipients

Give each person and each trusted CI job that needs the values a separate age
key. On a trusted machine, each person creates their key outside the checkout
and shares only the public recipient. Provision the CI key separately and keep
it in the CI secret store.

```sh
install -d -m 700 "$HOME/.config/sops/age"
age-keygen -o "$HOME/.config/sops/age/branchroom-dev.txt"
age-keygen -y "$HOME/.config/sops/age/branchroom-dev.txt"
```

In the repository root, add `.sops.yaml`. Replace the three placeholders with
the public recipients for two people and a trusted CI job.

```yaml
creation_rules:
  - path_regex: '^dev\.sops\.env$'
    age: >-
      age1pq1_replace_with_alice_recipient,
      age1pq1_replace_with_bob_recipient,
      age1pq1_replace_with_ci_recipient
```

## Encrypt and run

Create `dev.sops.env` from standard input. This example uses synthetic values.

```sh
sops encrypt --filename-override dev.sops.env > dev.sops.env <<'EOF'
DEMO_API_TOKEN=synthetic-token-v1
DEMO_DB_PASSWORD=synthetic-password-v1
EOF
```

Commit `.sops.yaml` and the encrypted `dev.sops.env`. Keep private keys and
plaintext out of the repository. SOPS leaves variable names visible.

On a trusted machine or in a trusted CI job, point SOPS at the private key
file and pass the values to the application at run time.

```sh
SOPS_AGE_KEY_FILE="$HOME/.config/sops/age/branchroom-dev.txt" \
  sops exec-env dev.sops.env 'test "$DEMO_API_TOKEN" = synthetic-token-v1'
```

Replace the test command with your application. Give agent workspaces only the
encrypted file or synthetic values. Keep age private keys and decrypted values
out of their files, environment and logs. Run commands that need real values
outside the agent workspace, using reviewed code that keeps values out of logs.

## Rotate values and offboard recipients

For routine value rotation, create the replacement at the service that issued
the credential. Pipe the replacement as a JSON string to `sops set`, so the
value stays out of command arguments and plaintext files. Set
`SOPS_AGE_KEY_FILE` to your key file before updating the synthetic token.

```sh
printf '%s\n' '"synthetic-token-v2"' |
  sops set --value-stdin dev.sops.env '["DEMO_API_TOKEN"]'
```

Deploy or reload consumers with the replacement, verify it works, then revoke
the old credential at its source.

When someone leaves, remove their recipient from `.sops.yaml`. With a remaining
recipient's key, update each affected file and rotate its SOPS data key before
putting any replacement values in it.

```sh
sops updatekeys dev.sops.env
sops rotate --in-place dev.sops.env
```

The removed recipient can still decrypt old ciphertext in Git history with
their key. Rotate every value they could read at its source, including values
in older revisions that still work. Commit the new recipient list and encrypted
files together, roll out the replacements, and revoke the old credentials.

Commands checked with [SOPS 3.13.3](https://github.com/getsops/sops/releases/tag/v3.13.3)
and [age 1.4.0](https://github.com/FiloSottile/age/releases/tag/v1.4.0).
