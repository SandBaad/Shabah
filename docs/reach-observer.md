# Learning in Reach

Reach can learn what an ordinary minute on a server looks like and say when one
is not. It is a read-only part: it never blocks, reroutes or restarts anything,
sends no notification and names nobody. Turn it on under **Reach, Learning**.

## What it looks at

| Input | Where it comes from |
| --- | --- |
| Connections that begin | A helper, `bin/reach-capture`, reads the packets of the REALITY inbounds over TCP on the network card that leads outside, up to eight addresses and ports. The panel finds them by itself and follows changes. |
| Connections turned away | The running Xray core tells the panel about every connection without a valid key. |

The two counts of each minute are all that the models see. A minute is closed 35
seconds after its end. It counts only when nothing was missed: no packet lost,
both inputs alive, and a minute without strangers is believed because the panel
knocks on its own inbound every hour and hears it.

## The models

| Model | Learns | Speaks |
| --- | --- | --- |
| Half-Space Trees | all the time, minute by minute | after 250 minutes |
| Isolation Forest | from the counts of the last two weeks, refitted once a day | after three to four days |
| LightGBM | only offline, from examples that somebody checked | when a model is put in by hand |

Until the first fit there is nothing to compare with, and the page says so. "Unusual" means beyond 99 of 100 ordinary minutes of the last day before the
fit. While something looks wrong, learning waits, so that trouble does not become
the new normal. Strangers who keep knocking for ten minutes while everybody else
is served are not trouble: those are old configs on phones, or scanners.

Besides the models, fixed rules look at the replies: many connections that end
early, that are reset without an answer, or answers that suddenly come late.

These are hints. They cannot tell an app, a person, a scanner or a filter apart,
and tests with made-up data say nothing about how often they are right for you.

## The helper

It runs under a user number of its own (the account `shabah-sensor` if you made
one, otherwise 61987) with one right, `CAP_NET_RAW`, no environment and no files.
It reads the first 8 kB of what a client sends, to see whether a TLS hello is
complete, and only the headers of what the server answers. Contents are wiped at
once. It ends together with the panel. In a container without `CAP_NET_RAW` the
page says that it cannot start; everything else in Reach goes on.

## What is kept

A private folder, `reach` beside the database: the state of the models, the last
15 minutes, and for 14 days the two counts of each learned minute. No addresses
and no names. Turning learning off keeps the folder; delete it to forget.

## Settings for the service

| Variable | Effect |
| --- | --- |
| `SHABAH_REACH_OBSERVER=off` | Reach without this part |
| `SHABAH_REACH_DIR` | another private folder: absolute, mode 0700, owned by the service user |
| `SHABAH_REACH_MODEL` | a reviewed model file made with `tools/reach/train.py` |
| `SHABAH_REACH_ANALYZER`, `SHABAH_REACH_CERTS` | send the counts of each minute to an analyzer of your own on a private address, over mutual TLS |
| `SHABAH_REACH_TAP` | a local socket for an older standalone collector. It carries addresses, so protect it |

An admin can read the full report: POST `xui/reach/observer` in the panel's own
session. `bin/reach-observer` replays recordings, checks models and shows a saved
state: `reach-observer status -dir /etc/shabah/reach -text`.

## A LightGBM model of your own

```sh
python3 -m venv v && v/bin/pip install -r tools/reach/requirements.txt
v/bin/python tools/reach/train.py "$WORK" --field "$REVIEWED_JSON"
```

The file holds `history`, `train` and `validation`; each record has a `minute`
and `x`, the two counts. History needs `healthy: true`; the others need
`verified: true`, an `episode`, a `family` and `label` 0 or 1, at least 100 of
each for training and 50 for validation. Without `--field` the script trains on
made-up data, only to test the programs. Never use that result on a server.
