# frens PM skill

Install the CLI from the checkout with `./install.sh`. The lead needs
`frens` and `rex` on PATH in a Rex pane, plus the harnesses it will launch.

To use the plugin in Claude Code, run these commands from the repository root.

```sh
claude plugin marketplace add .
claude plugin install frens@frens-marketplace
```

Start a new Claude Code session in Rex and enter
`/frens:frens 2 <goal>`. A skill-capable harness can load the same playbook
from `skills/frens/SKILL.md` in this plugin. Every team member communicates
through the CLI.

To register the marketplace directly from GitHub, use
`claude plugin marketplace add justinGrosvenor/frens` in place of the local
marketplace command. Then install `frens@frens-marketplace` as above.
