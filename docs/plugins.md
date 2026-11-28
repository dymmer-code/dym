# Plugins of `dym`

A **plugin** is a program called `dym-<name>` that gives `dym <name> ...` a set of commands of its own. `dym mailserver
sync` runs the program `dym-mailserver` with `sync` as its argument. Plugins let `dym` grow (a mail server, a web server)
without putting everything in one binary, and without Dymmer ever installing anything on your host.

**Dymmer never installs a plugin.** The owner of the host does, with `dym plugin install`. Dymmer only sees what the
[daemon](daemon.md) announces afterwards.

## Where plugins live, and when one is run

| Who runs `dym` | Directories searched, in order |
| --- | --- |
| root | `/usr/local/libexec/dym` |
| any other user | `~/.local/libexec/dym`, then `/usr/local/libexec/dym` |

A plugin is looked for **only there, never in the `PATH`**. A program called `dym-foo` somewhere in the `PATH` is not a
plugin. As root, `~/.local/libexec/dym` is not read either.

`dym` refuses to run a plugin, and says why, unless:

- it is a **regular file** (a link is never followed) and it is executable;
- the file and its directory belong to **the user who runs `dym` or to root**;
- **nobody else can write** the file or the directory (no group or world write bit).

A program that is in a directory and is not safe is an error. `dym` does not skip it to run another one further on.

A command of `dym` itself (`domain`, `daemon`, `plugin`, ...) always wins: a plugin cannot stand in for one. A name that
is not a plugin is reported as an unknown command.

## What a plugin receives

The plugin is run in place of `dym` (the process is replaced, like `git` does with its subcommands), so what it prints and
the code it ends with are the ones of the command that was typed. Its environment is the one of `dym`, plus:

| Variable | Meaning |
| --- | --- |
| `DYMMER_TOKEN` | The **secret of the profile** of the server that the plugin works with. The plugin never reads the file and has nothing to store. |
| `DYM_PLUGIN` | The name of the plugin. |
| `DYM_BIN` | The path of the `dym` that ran it, so the plugin can call back (`$DYM_BIN ext ...`). |

The secret of the profile is read from `/usr/local/etc/dym/profile-secret-<kind>` (root) or
`<config dir>/dym/profile-secret-<kind>` (any other user), where the kind is `mail` for the plugin `mailserver` and `web`
for the plugin `webserver`: each server of a host has **its own secret**, so a host that is both has two, and a plugin is
given only its own. A plugin that works with no profile is given none. `dym host mail register` and `dym host web
register` write them (see below). The file is only used if it is a regular file, reached without a link, owned by the user who runs `dym`,
readable by nobody else (`0600`) and holding a token of 43 characters (`A-Z a-z 0-9 _ -`). A file that is there and does
not meet that **stops the command before the plugin runs**. Without the file, the plugin runs and a `DYMMER_TOKEN` that
was already in the environment is left alone.

A plugin is code of the owner of the host, running with the owner's rights. Install only plugins you trust.

## `dym plugin`

```sh
dym plugin list                              # anyone: what can be run, which version, and whether it would be refused
dym plugin install <directory|file.tar.gz>   # needs permission to write in the directory of plugins
dym plugin remove <name>                     # the same
```

`install` and `remove` depend on **where you can write**: root installs for the whole host, a user in
`~/.local/libexec/dym`. There is no other rule.

### The package

A package is a directory, or a `.tar.gz` with one, that has a `plugin.yaml`:

```yaml
name: mailserver               # the plugin is run as `dym mailserver ...`: lowercase letters, digits and dashes
version: 0.1.0
program: dym-mailserver        # the executable: a file of the package
daemon: mailserver.yaml        # optional: what the daemon has to allow (a fragment of daemon.d, see below)
sudoers: mailserver.sudoers    # optional, only when root installs: rules for /etc/sudoers.d
```

The files named are **files of the package**: no directory, no `..`, no link. In a `.tar.gz` only files and directories
are accepted, with names that stay inside the package and within a size limit.

### What `install` does

`dym plugin install` reads the package, **shows what will change and asks** before doing anything (`--yes` skips the
question; without a terminal it refuses unless `--yes` is given; `--dry-run` only shows):

```
Install mailserver 0.1.0 (replaces 0.0.9)

Files:
  /usr/local/libexec/dym/dym-mailserver
  /etc/dym/daemon.d/mailserver.yaml
  /etc/sudoers.d/dym-mailserver

The daemon will allow:
  actions: mail-status, mail-sync (privileged: mail-sync)
  services: systemctl postfix
  logs: postfix

Rules for sudoers:
  alice ALL=(root) NOPASSWD: /usr/bin/systemctl restart postfix
```

Everything that can fail because of the files is checked **before** anything is put in place: the fragment is checked
against the configuration of the host (a name that is already declared is refused now, not when it is used), the
sudoers rules are checked with `visudo -cf` on a temporary file, and the files are written next to where they go. Only
then are they renamed, the rules of sudoers first and the program last. If a rename fails, what this call put in place is
removed. The installation is written down in `/var/lib/dym/plugins/<name>.json` (root) or
`~/.local/share/dym/plugins/<name>.json`.

`remove` deletes only what `install` put, and the files it deletes come **from the name of the plugin, not from the record**,
so a record that was changed cannot make `dym` delete something else. A plugin that was put in the directory by hand
was not installed by `dym` and is removed by hand.

## Fragments of the daemon: `daemon.d`

A plugin that needs the daemon to allow something (an action Dymmer may ask for by name, a service, a log) leaves a
**fragment** in `daemon.d`, next to the [configuration file](daemon-configuration.md): `/etc/dym/daemon.d/<name>.yaml`
for root. A fragment has the same shape as the configuration file, and the daemon joins all of them with the file of the
owner. It is read again for every order, like the file itself.

| Rule | Why |
| --- | --- |
| A fragment with a mistake is refused **as a whole**; the others keep working. | Refusing a fragment can only allow less, never more. |
| `daemon.yaml`, the file of the owner, with a mistake still refuses everything. | It is what you trust. |
| A fragment cannot set `privilege`. A privileged action uses the one of the owner, and a fragment with a privileged action is refused if the owner has none. | A plugin must not choose what is put before a command. |
| An action, a Compose project or a memory target that is declared twice (by the owner and a fragment, or by two fragments) refuses **every** fragment that takes part. | Nobody wins a repeated name by being first. The owner's file always keeps what it declares. |
| Services, logs and units that two files name are added once. | They allow the same thing. |
| Only regular files named `*.yaml` count; a link is refused. | |

`dym daemon --check-config` reads the file **and** the fragments, and fails if one of them cannot be used, saying which and
why. When an order names an action that does not exist and some fragment was refused, the answer says so.

## Registering this host as a mail server or a web server

Once the daemon is [paired](daemon.md), the owner of the host says from the host that it is a mail server or a web server,
and Dymmer creates the profile of that server. It is not an administrator's job.

```sh
dym host mail register --hostname mail.example.com
dym host web register  --hostname www.example.com
```

What it needs:

- a **token of the API** with the scope `mail_server:register` or `web_server:register` and **no restrictions** (the
  scopes are chosen when the token is created in Dymmer). It is the owner's consent: it is used for this and not kept;
- the host **paired** with `dym auth daemon`, and a request that comes from one of the addresses of its inventory;
- `--hostname`: the fully qualified name the server answers to (by default, the hostname of the host). One server of each
  kind for each host, and a name that belongs to another server is refused.

Dymmer creates the server **owned by you** (it can only serve your own domains), gives its **secret once**, and `dym`
writes it to `profile-secret-mail` or `profile-secret-web` in the secrets directory (`/usr/local/etc/dym` for root, the
config directory of the user otherwise), mode `0600`, which is where the plugins `mailserver` and `webserver` read it.
Nothing is written unless Dymmer accepts, and the file is checked to be writable *before* asking, so a secret is never
issued that cannot be kept. Running the command again proves itself with the secret it has and changes nothing.

**One server of each kind is free** for every user (one mail server, one web server and one builder). Any other one is
registered all the same, and the command says so, but it **cannot sync with Dymmer until you have a right for it**: the
rights are bought in Dymmer for a period and are a pool for every kind. If a right ends, the newest extra servers stop
syncing; when it is renewed they work again. Nothing has to be changed on the host.

The owner sees the servers of the host on its page in Dymmer and can **revoke** the secret there; the server stays
registered and cannot ask Dymmer anything until a new secret is issued.

## Writing a plugin

A plugin is any executable. Follow the conventions of the host:

- take its subcommands and options from the arguments (`dym-mailserver sync --dry-run`);
- use `DYMMER_TOKEN` and `$DYM_BIN` to talk to Dymmer; never ask for a token or keep one;
- name each action it registers in its fragment, and write the exact `sudoers` line for each thing that needs privilege
  (never `ALL`);
- print for a human, and end with a code other than 0 when it fails.

The commands that a mail server or a web server plugin has to offer are defined with each of them.
