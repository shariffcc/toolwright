# tw share

Share a file or folder with a phone or another computer on your network
for a few minutes, or receive files from it.

```
tw share <file|dir> [--all] [--pin] [--once] [--expire 10m] [--bind ADDR]
tw share --receive [dir] [--max-size 2G] [--max-total 20G] [--pin] [--once] [--expire 10m] [--bind ADDR]
```

| Flag | Meaning |
|---|---|
| `--pin` | also require a random 6-digit PIN, shown next to the URL |
| `--once` | stop after the first complete download (with `--receive`: the first upload) |
| `--expire` | stop after this long (default `[share] expire`, 10m) |
| `--bind` | listen on this address instead of the LAN address (never `0.0.0.0`, `::` or `::ffff:0.0.0.0`) |
| `--all` | for a folder: include hidden files and folders (`.env`, `.git`, `.ssh`...) |
| `--receive` | serve an upload form; files land in `dir` (default `[share] receive_dir`) |
| `--max-size` | with `--receive`: the largest file accepted (default `[share] max_size`, 2G) |
| `--max-total` | with `--receive`: all files together (default 10 × `--max-size`); the share stops when it is reached |

## How it stays safe

- **One network only.** tw listens on the IPv4 address of the interface
  that has the default route (from `/proc/net/route`), on a random port,
  never on all interfaces. Without a default route, give `--bind`
  (`--bind 127.0.0.1` to test on the same machine).
- **A secret URL.** The URL path is a random 128-bit token,
  `http://192.168.1.5:43121/<token>/`. Any other path, including a wrong
  token, is a plain 404.
- **An optional PIN.** With `--pin` the page first asks for the 6-digit
  PIN. After 5 wrong PINs the share stops.
- **It ends.** After `--expire`, after one complete transfer with
  `--once`, or on Ctrl-C. At expiry or Ctrl-C a transfer still running
  is cut, a long download too; an upload cut that way leaves nothing
  behind (see below). With `--once` other running requests get up to 5 s
  to finish. tw exits only after every request handler has finished.
  Idle connections are closed after 30 s.
  A download counts as complete only when every byte was sent; `HEAD`
  requests and cut-off downloads do not count. Range requests are not
  supported.
- **Symlinks are never followed.** A symlink given as the file to share is
  refused. A folder is streamed as a zip (no temporary file) and the zip
  leaves out every symlink in the tree, to files or folders, inside or
  outside it, as well as FIFOs, sockets and devices. Files are opened
  only if they are still the regular file that was listed. `tw share /`
  is refused; every entry in the zip is `<folder>/...`, never absolute
  and never with `..`.
- **Hidden files stay home.** A folder zip leaves out hidden files and
  folders (names starting with `.`: `.env`, `.git`, `.ssh`...) unless you
  give `--all`. The ready message says how many were skipped (a hidden
  folder counts once), and `skipped_hidden` in the JSON.
- **Plain HTTP.** There is no TLS: anyone on the same network can see what
  is transferred. Use it on networks you trust.

## Receiving files

`tw share --receive` serves an upload form (several files at once).
Uploads are streamed straight to disk, never held in memory:

- files land only in the receive folder (created with mode 0700 if
  missing); each file is created with mode 0600;
- the name the browser sends is reduced to a safe base name: no folders
  (`/` or `\`), no NUL, control or invisible format characters (such as
  U+202E, which makes `a\u202Egpj.exe` show as `aexe.jpg`), no leading dots (so no
  hidden files, never `.` or `..`), at most 200 bytes; an empty name
  becomes `upload`;
- a name the browser sends with a raw NUL byte cannot be parsed at all:
  that file is refused and nothing is written;
- under sudo, every folder tw creates (also `~/Downloads` on a fresh
  account) and the received files belong to the user who ran sudo, not
  to root;
- each upload is written under a hidden temp name (`.tw-share-*.part`) and
  gets its real name only once it is complete, so a half-received file
  never appears under its real name; temp files of uploads cut off at
  expiry or Ctrl-C are removed before tw exits;
- a name that is taken gets ` (1)`, ` (2)`... before the extension
  (`photo (1).jpg`); the final name is made with a hard link, which fails
  rather than replace anything (on a filesystem without hard links the
  file is copied into a name created with `O_EXCL`), so nothing is ever
  overwritten, not even through a symlink;
- a file over `--max-size` is refused (HTTP 413) and its partial file is
  removed; files of the same upload that were complete before it are
  kept. A cut-off upload is removed too;
- one share accepts at most `--max-total` bytes and 1000 files in all,
  counted while uploads stream: the upload that would go past either
  limit is refused (HTTP 413, its partial file removed) and the share
  stops.

## Output

On a terminal tw prints the URL, the PIN if any, and a QR code to scan
with a phone (drawn with half-block characters, light modules filled,
which suits a dark terminal background). Each download, upload, refused
upload and wrong PIN is reported on stderr as it happens, and a summary
when the share stops.

With `--json` tw prints **one** envelope as soon as the server is ready,
then keeps serving until the share ends; nothing more is written to
stdout. `data` has `url`, `mode` (`send` or `receive`), `path`, `name`
(the download name; `<folder>.zip` for a folder), `dir`, `size` (a file's
bytes), `pin` (only with `--pin`), `expires_at`, `once`, `max_size` and
`max_total` (receive) and `skipped_hidden` (hidden entries a folder zip
leaves out). A script can read the URL from it and wait for tw to exit.

`--dry-run` checks the arguments and the address and prints what would be
shared, without listening or creating anything.

## Example

```console
$ tw share report.pdf --pin --once
Sharing report.pdf (470.8 KiB) until 09:10:00, once
  http://192.168.1.5:43121/k5ufq3s2xw7c4mjnrphv6ebtla/
  PIN: 042917
█████████████████████████████████
██ ▄▄▄▄▄ ██▀▄ ██▄ ▀██  █ ▄▄▄▄▄ ██
...
· plain HTTP: anyone on this network can see the transfer. Ctrl-C stops sharing
✓ sent report.pdf (470.8 KiB) to 192.168.1.23
· share done (--once): 1 download(s), 0 upload(s)
```

## MCP

Never exposed: an agent cannot open a share.

## Exit codes

0 when the share ends (expiry, `--once`, Ctrl-C, the receive limits, or
too many wrong PINs, which is a warning). 2 for bad flags, a symlink or
special file to share, `tw share /`, or `--bind 0.0.0.0`. 1 when the file or folder does not exist, or there is
no default route and no `--bind` (`not_found`). 4 when a file or the
receive folder cannot be read or created (`permission_denied`).
