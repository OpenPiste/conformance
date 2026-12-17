# OpenPiste conformance

A test runner that checks the behaviour of OPP2 implementations (scoring apparatus and competition management software) against the specification in [OpenPiste/protocols](https://github.com/OpenPiste/protocols).

The JSON Schemas in the protocols repository check whether a message is well formed. This runner checks whether a device or program behaves as the spec requires: it connects to an MQTT broker, plays one role (software or apparatus), and checks the other side.

Status: a first version checks a scoring apparatus. The runner plays the competition software and a remote control, and watches what the apparatus on one piste publishes. It has 89 cases against `docs/level2.md` of OpenPiste/protocols at commit `f866f9d0060394594ef610a4949e34680f8fd7c4` (14 December 2026), OPP2 version 1.0, and the first lines of every run say so. Checking competition software, with the runner as the apparatus, is not started. See [OpenPiste/protocols#41](https://github.com/OpenPiste/protocols/issues/41) for the proposal and the agreed conventions.

## Run it

There are no releases yet. With Go 1.25 or later:

    go build -o conformance .
    ./conformance -piste 7 -broker tcp://192.168.1.10:1883

With no broker to hand, `-embed :1883` starts one inside the runner. Point the
apparatus at this machine and run:

    ./conformance -piste 7 -embed :1883

The binary needs nothing installed. It cross-compiles with `GOOS=linux`,
`GOOS=windows` or `GOOS=darwin` and `CGO_ENABLED=0`.

Start with the apparatus switched off. The runner deletes the retained
`apparatus` topics of that piste while the apparatus is off, so each run starts
from an empty piste. Do not run it on a piste that is in use.

## What it prints

One line per case, with the section number and title of the specification:

    PASS  25.8 ACK and NAK handling: Ending, ACK: state W
    FAIL  the apparatus broke a MUST
    WARN  the apparatus broke a SHOULD
    SKIP  the case could not be run, with the reason

A plain statement of what the apparatus does, such as a row of the Section
25.3 table or an M in a field table, counts as a MUST. A case that cannot get
the apparatus into the state it needs is a FAIL that starts with "blocked".
The last line is a summary. The exit status is 1 if any case failed.

`-list` prints the cases without running them. `-trace` prints every message
on the piste to stderr.

## Hands on the apparatus

BEGIN, HALT, RESET and END go over `remote/control` (Section 24). Everything
else needs a hand on the apparatus. The runner prints a line such as

    >> start: start the stopwatch on the apparatus, then press Enter (or type skip)

and waits for a line on stdin. Enter means done. `skip` skips the case. The
word after `>>` is fixed, so a script can do the operator's part. These are
the words: `on`, `off`, `begin`, `halt`, `reset`, `end`, `start`, `next`,
`prev`, `point-left`, `hit-left`, `swap`, `drop`.

If the apparatus does not take a command from the remote, the case for that
command fails and the later cases ask for the button instead. `-manual
END,RESET` asks for those buttons from the start.

`-timeout` is how long the apparatus has to react (3 s), `-quiet` how long the
runner watches that nothing happens (700 ms) and `-slow` how long a boot or a
last will may take (30 s).

## The cases

Every case is in `cases.go` and is written from the text of the
specification, never from what a device was seen to do. To add one, find the
sentence it checks, give the case that section's number, and
check that it can fail.

Not covered yet, with the reason:

- Section 4.2, the default broker name `openpiste.local`. It cannot be seen from the broker.
- Section 12 (`blade_contact`, `contacts`) and Section 20 (`medical`). They are optional. The fields are checked if the apparatus publishes them, and nothing makes it do so.
- Section 13, the `software/score` statuses other than `U`, and `round_score`.
- Section 21 (`video_review`), Section 25.7 (`RESERVE`) and Level 3.
- Section 25.3, the end of a break (Pause to Halt). The length of a break is not in the specification, so the runner would have to wait for a time it does not know.
- Section 25.4, the END of a tied bout. The apparatus may hold it back or publish it, so neither is a failure. The runner always ends a bout at 5:3.
- Section 25.8, the refusal message on the apparatus's display.
- Section 27.5, wraparound of `seq` after 2^32 messages.
- Section 28, whether a session timestamp (flag 0x01) counts up correctly, and Section 28.4 (NTP accuracy).
- Section 30, TLS, access control and provisioning.
