# Announcement draft

**frens is a PM for a team of agent panes, built for Rex.** Give one agent
session a goal. It stays on as PM, opens a pane for each teammate, and assigns
the work. You can step into any pane to ask a question or steer a change.

We used frens to harden frens itself. One teammate was writing the README
while another worked on cleanup. Checking an example, the docs writer spotted
a window where cleanup could remove a new teammate's checkout before its
owner appeared in the roster. The reviewer held the pull request. The developer
fixed both cleanup paths and added a regression test. The PM merged after the
reviewer checked the fix and CI passed.

A quick investigation can be as simple as two frens reading one checkout and
sending back what they find. For unattended changes to a protected branch,
give each writer its own worktree and branch. The writer opens a pull request,
the reviewer records a verdict, and the PM merges on green CI under the
repository's branch protection rules.

The PM can follow a long run without watching every pane. A stuck fren sends
its question to the PM's inbox. A fren about to change a shared schema can
pause at a named gate for sign-off. When you come back, the roster shows who
is still working, the channel keeps the discussion, and the pull requests
show what landed.
