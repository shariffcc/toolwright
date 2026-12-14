# tw ssh

Is my SSH setup safe? Keys, permissions, authorized_keys, hosts, and who
tried to log in.

```
tw ssh [--json|--plain]
```

tw checks the `~/.ssh` of the user who runs it (under sudo, the user who
ran sudo):

- **Keys:** every private key (recognized by its `-----BEGIN ... PRIVATE
  KEY-----` line) and every `.pub` without its private key. For each one
  tw shows type, size in bits, SHA256 fingerprint (as `ssh-keygen -l`
  prints it), comment, permissions, and for private keys whether there is a
  passphrase. The type and fingerprint come from the `.pub` file. Without
  one, they come from the public half that the OpenSSH key format stores
  unencrypted (an old PEM key then shows only its type). The passphrase test
  is `ssh-keygen -y -P "" -f <key>`: if an empty passphrase opens the key,
  it has none. ssh-keygen runs with no terminal and a 5-second timeout, so
  it can never prompt. Its output is discarded. Only ssh-keygen's
  "incorrect passphrase" means `yes`; any other error, and a key whose
  permissions are unsafe (ssh-keygen refuses such keys), is `unknown`.
- **Permissions:** `~/.ssh` and each private key must not be accessible by
  group or others, and must be owned by you. Anything else is a problem
  (exit 3), with the `chmod` that fixes it. A key without a passphrase,
  a DSA key, or an RSA key under 2048 bits is a warning.
- **authorized_keys:** each key's type, size, fingerprint, comment and
  options (`from=`, `command=`, `no-pty`, `restrict`, ...). A key that
  appears twice is a warning, as is a line that is not a key, or a file
  that others can write to or that is owned by someone other than you or
  root (sshd ignores such a file).
- **Hosts** from `~/.ssh/config` and the files it includes (`Include`,
  wildcards in the last path part only): patterns, HostName, User, Port,
  IdentityFile and ProxyJump. `Match` blocks are skipped.
- **Failed logins in the last 24 hours**, counted by source address and by
  user. tw reads the journal by syslog identifier (`journalctl -t sshd -t
  sshd-session`; OpenSSH 9.8+ logs as `sshd-session`). Without systemd it
  reads `/var/log/auth.log`. Lines counted are `Failed <method> for
  [invalid user] <user> from <addr>` and `Invalid user <user> from <addr>`.
  sshd logs an unknown user twice for one attempt (`Invalid user` when the
  connection starts, then `Failed password for invalid user`), so tw counts
  an `Invalid user` line only when the same sshd process logged no `Failed`
  line. Three wrong passwords in one connection count as three. The user
  name is chosen by whoever connects (it may contain spaces or
  `from 1.2.3.4`), so tw reads the address from the end of the line, where
  sshd writes it.

Reading sshd's log needs root or the `adm` or `systemd-journal` group.
Without them journalctl shows nothing and still exits 0, so tw first checks
whether it runs as root or the process has one of those groups. Otherwise it
shows the part as **blocked** with the fix. A group you were just added to
counts only after you log in again.

**Key material is never printed, stored or returned**, not even public
keys: only fingerprints.

## Example

```console
$ tw ssh
~/.ssh  0700  ok

KEY                      TYPE     BITS  FINGERPRINT                                         PASSPHRASE  MODE    COMMENT
~/.ssh/id_ed25519        ED25519  256   SHA256:P13GnfitFVbYr2UrDuL71MnY2yWN+8pay1tCN9rqSpE  yes         0600    you@laptop
~/.ssh/deploy (no .pub)  ED25519  256   SHA256:qsJfL4DUpZRMjdvmKbH307+Vg6QIKpNivRYw0urPq/0  unknown     0644 !  -
~/.ssh/deploy: group/others have access (chmod 600 /home/you/.ssh/deploy)

LINE  AUTHORIZED KEY  FINGERPRINT                                         COMMENT     OPTIONS                  NOTE
1     ED25519         SHA256:P13GnfitFVbYr2UrDuL71MnY2yWN+8pay1tCN9rqSpE  you@laptop  -                        -
4     ED25519         SHA256:P13GnfitFVbYr2UrDuL71MnY2yWN+8pay1tCN9rqSpE  you@laptop  -                        duplicate of line 1

HOST                 HOSTNAME      USER    PORT  IDENTITY           PROXYJUMP
web web.example.com  203.0.113.10  deploy  2222  ~/.ssh/id_ed25519  -

Failed logins (24h, journal): 5
FROM ADDRESS  FAILURES  USER    FAILURES
198.51.100.7  4         root    3
127.0.0.1     1         admin   1
                        tester  1
tw: 1 unsafe permission problem(s) in /home/you/.ssh
```

## JSON

`data` has:

- `dir`, `exists`, `dir_mode` (e.g. `"0700"`) and `dir_problem`;
- `keys[]`: file, kind (`private` or `public`), public_file, type
  (`ED25519`, `RSA`, `ECDSA`, `ED25519-SK`, `ECDSA-SK`, `DSA`, `-CERT`
  suffix for certificates), bits, fingerprint, comment, mode, passphrase
  (private keys: `yes`, `no` or `unknown`) and problem;
- `authorized_keys[]`: line, type, bits, fingerprint, comment, options,
  duplicate_of (the line of the first entry with the same key), and
  `authorized_duplicates`;
- `hosts[]`: patterns, hostname, user, port, identity_files, proxy_jump,
  file and line;
- `failed_logins`: status (`ok`, `blocked`, `unavailable`), source
  (`journal` or the auth.log path), hint, since, total, by_address[] and
  by_user[] (name, count; most first);
- `unsafe`: the number of permission problems.

## MCP

The `ssh` tool takes no options and returns the same `data`. Like the CLI,
it never returns key material. With unsafe permissions the result is an
error (`check_failed`), and the report is still in `data`.

## Exit codes

0 when the permissions are safe, including when there is no `~/.ssh`, the
logins are blocked, or there is no journal and no auth.log (a warning).
3 when `~/.ssh` or a private key is accessible by group/others or owned by
someone else (`check_failed`, with the report still in `data`).
