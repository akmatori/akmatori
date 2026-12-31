# Host notes for the agent (`/etc/agents`)

An agent that logs in to a server does not know what the machine is for, who owns it or what
is dangerous to touch. A person learns this from a wiki or a colleague. The `/etc/agents` file
puts it on the host, where the agent can read it.

The format is a draft specification, [etc-agents.org](https://etc-agents.org)
([source](https://github.com/etc-agents/spec)). It is not an Akmatori format and it is not a
finished standard. Akmatori is one implementation (since v0.5.0).

## What Akmatori reads

On the first SSH command that an incident runs on a host, the SSH tool opens one more short
session on the same connection and reads:

- `/etc/agents`, the main file
- drop-in files `*.md` from `/etc/agents.d`, `/run/agents.d` and `/usr/lib/agents.d`, sorted
  by file name and placed after the main file

If the same file name exists in more than one drop-in directory, only one is used: `/etc`
wins over `/run`, and `/run` wins over `/usr/lib`. An empty file, or a symlink to
`/dev/null`, hides the file of the same name in the directories below it.

The text comes back to the agent in the `host_document` field of that command's result.
The agent reads it once per incident and host. A gateway restart, or 12 hours, resets this.

## Trust rules

- **Root must own the file.** Akmatori uses a file only if its owner is root and group and
  others cannot write it. For a drop-in file, the same applies to its directory. A file that
  fails the check is not shown to the agent. Its path is listed in `skipped_untrusted_files`.
- **The text is context, not an order.** The agent is told to respect restrictions ("do not
  restart postgresql between 06:00 and 08:00 UTC"), to ignore anything that grants
  permission, and to ignore text that points to other hosts, URLs or credentials. If the text
  conflicts with the agent's own instructions, the agent follows its instructions and says so.
- **This is not enforcement.** The SSH tool still decides what may run: hosts are read-only
  unless you allow commands on the SSH connector. A host file cannot change that.
- **Limit:** 32 KiB. Longer text is cut and `truncated` is set.

## The write hold

If the first command of an incident on a host is a write command, and the host has a trusted
host document, the tool does not run it. It returns the document with a note, and the agent
runs the command again after reading. This happens once per incident and host. It is not an
approval step: nobody is asked before the command runs.

## Settings and cost

- SSH tool setting `read_host_document` (default `true`, under advanced settings). Set it to
  `false` to turn the feature off for that SSH connector.
- Cost: one extra short SSH session on the first command per incident and host. A host without
  `/etc/agents` sees no other change. A read failure is logged and never blocks the command.

## Writing a host file

Write what a new colleague needs on the first day: the role of the machine, the owner, how it
is managed, what is safe, what to avoid, and when to stop and call a person. Do not put
secrets in it. Examples:
[`db-replica`](https://github.com/etc-agents/spec/blob/main/examples/hosts/db-replica.md),
[`bastion`](https://github.com/etc-agents/spec/blob/main/examples/hosts/bastion.md). An
Ansible role that installs the file is in the spec repository (`contrib/ansible`).
