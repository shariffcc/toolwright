# tw cron

Everything scheduled on this machine, in plain English, soonest first.

```
tw cron [--json|--plain]
```

**Sources**

| Source | Read from |
|---|---|
| your crontab | `crontab -l` (as root: every user's file in `/var/spool/cron/crontabs`) |
| the system crontab | `/etc/crontab` |
| package and admin jobs | `/etc/cron.d/*` |
| folder scripts | `/etc/cron.hourly`, `cron.daily`, `cron.weekly`, `cron.monthly` |
| systemd timers | the system's, and yours (under sudo: those of the user who ran sudo) |

Other users' crontabs are readable only by root; without root a warning
says they were left out.

**Schedules** are said the way you would: "Every 5 minutes", "Every Monday
at 02:00", "On day 1 of the month at 06:52". A schedule too irregular for a
short sentence is shown as written. `--json` always has the raw expression
too.

**Next run.** For crontab lines tw computes it with its own parser, following
Debian's cron (3.0pl1, the cron on Debian 12, Ubuntu 22.04 and 24.04):

- when both day of month and day of week are restricted, a day matching
  *either* counts; a field starting with `*` (even `*/2`) means "any";
- daylight saving time: a job at a fixed time that the clock skips runs
  right after the change, and does not run twice when an hour repeats;
- `CRON_TZ` is not supported by this cron, so a crontab that sets it gets a
  warning and its times are the system's.

For timers the next run is systemd's own, which includes any random delay
(`apt-daily.timer` says 06:00 and 18:00 but runs within 12 hours of that).

**Folder scripts** run at the time of the `run-parts` line in `/etc/crontab`
that runs their folder. Debian's lines start with `test -x
/usr/sbin/anacron ||`: when anacron is installed (Ubuntu desktops) it runs
the daily, weekly and monthly folders once a period whenever the machine is
on, so those scripts show as "Daily, by anacron" with no next run. Only
executable files with run-parts names (letters, digits, `_` and `-`) count,
like run-parts itself.

**Warnings** point at jobs that silently never run:

- a file in `/etc/cron.d` that cron ignores: a dot in its name
  (`backup.cron`), not owned by root, writable by group or others, more
  than one hard link, or a symlink not owned by root (symlinks owned by
  root are followed, as cron does);
- a script in a cron folder that no `/etc/crontab` line runs;
- a line cron cannot parse.

A `%` in a crontab command ends the command (the rest is its input), so
tw shows the command only up to there, as cron runs it. `\%` is a literal
`%`; a backslash before anything else stays, so in `\\%` the `%` still ends
the command.

## Example

```console
$ tw cron
NEXT              SCHEDULE                        COMMAND                                             USER  SOURCE
14:05             Every 5 minutes                 echo hi                                             you   crontab -l:1
tomorrow 06:25    Every day at 06:25              /etc/cron.daily/dpkg                                root  /etc/cron.daily/dpkg (/etc/crontab:19)
2026-12-20 03:30  Every Sunday at 03:30           test -e /run/systemd/system || SERVICE_MODE=1 /us…  root  /etc/cron.d/e2scrub_all:1
2027-01-01 00:00  On day 1 of the month at 00:00  logrotate.service                                   -     logrotate.timer
-                 Every Monday at 00:00           fstrim.service                                      -     fstrim.timer
```

NEXT is the time for a run today, `tomorrow` and the time, a weekday and
time within the week, the date further out, and `-` for jobs run at boot,
by anacron or not scheduled. Jobs due at the same time are listed by file
and line.

## JSON

`data.jobs[]`, soonest first, each with `schedule` (plain English),
`expression` (as written: a cron expression or macro, or systemd's
`OnCalendar=…`/`OnBootUSec=…` triggers; empty for scripts run by anacron),
`next` (absent when there is none), `command` (for a timer, the unit it
starts), `user` (absent for system timers: the service's `User=` decides),
`source` (`file:line`, `<script> (/etc/crontab:<line>)`, or the timer unit,
with ` (user)` for your timers) and `kind` (`crontab`, `cron_folder` or
`timer`).

## Exit codes

0, also when a source cannot be read (a warning says which). 2 for a bad
flag.
