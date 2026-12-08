# frens brings a team of coding agents into Rex

Give your current agent a goal and let it lead a team. With frens, each
teammate gets a role and a Rex pane. You can watch the work, join a pane to
steer it, or read the shared channel to see how a decision was made.

While we were building frens, the docs writer spotted a race in worktree
cleanup. Cleanup could remove a new teammate's checkout before the teammate
appeared in the roster. The reviewer held the PR while the developer fixed
the race and added a regression test. The PM merged it after review and CI.
[Read the review and fix](https://github.com/justinGrosvenor/frens/pull/23)

Try it with two agents and a README. Ask one to follow the setup instructions
and the other to check the commands against the source. Both report back to
the same inbox. When you're ready to ship code, give each writer a worktree
and have a reviewer check each PR before it lands under your GitHub branch
protection rules. [Get started with frens](https://github.com/justinGrosvenor/frens#quickstart)
