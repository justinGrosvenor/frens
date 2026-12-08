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

The repository itself hosts the marketplace. Once the owner makes it public,
users can register it with
`claude plugin marketplace add justinGrosvenor/frens` and install
`frens@frens-marketplace`.
