<p align="center"><img src="avatar.svg" width="128" alt="pr-reviewer owl"></p>

# pr-reviewer

Terminal app with three views:

- **To review:** list open PRs, open one, Claude reviews it, edit the suggested
  [Conventional Comments](https://conventionalcomments.org), then post them one by
  one or submit them together as a GitHub review with a verdict.
- **My PRs:** which of your PRs can merge, what the others still need, and have
  Claude resolve their merge conflicts.
- **To test:** have Claude test an issue in a browser on your local stack, read
  the HTML report, and post the result on the issue.

Requires `gh` (authenticated) and `claude` on your PATH. Written in Go, with
[Bubble Tea](https://charm.land/bubbletea) and
[modernc.org/sqlite](https://modernc.org/sqlite) (pure Go, so no cgo).

```sh
go install . && pr-reviewer                     # PRs where your review is requested
pr-reviewer -repo acme/shop                     # newest open PRs in one repo
pr-reviewer -team acme/web-team                 # also a team's PRs, tagged
pr-reviewer -model opus -limit 50
pr-reviewer -h                                  # all flags
```

![The list of pull requests to review](docs/to-review.svg)

## Keyboard shortcuts

Press `?` in the app for this list. Comments open in `$VISUAL` or `$EDITOR`.

**Everywhere**

| Key | What it does |
|---|---|
| `?` | show this list |
| `j / k, ↓ / ↑` | move or scroll down / up |
| `ctrl+d / ctrl+u` | half a page down / up |
| `g / G` | to the start / end |
| `o` | open in the browser |
| `esc, h, ←` | go back |
| `q, ctrl+c` | quit |

**Lists**

| Key | What it does |
|---|---|
| `tab, 1 / 2 / 3` | switch between To review, My PRs and To test |
| `enter, l, →` | open the PR or issue |
| `r` | refresh from GitHub (also happens every minute) |

**To review**

| Key | What it does |
|---|---|
| `/` | filter as you type; enter searches GitHub, esc clears |
| `t` | show all, my team's or approved PRs |
| `s` | sort by last update or creation |

**A review**

| Key | What it does |
|---|---|
| `space` | tick or untick the comment |
| `e` | edit the comment in your $EDITOR |
| `p` | post this comment now (asks first) |
| `S` | submit the ticked comments as one review |
| `d` | show the diff at this comment |
| `u` | the UI test of this PR |
| `x` | show or hide findings the challenger refuted |
| `R` | run the review again (asks first) |

**Submitting a review**

| Key | What it does |
|---|---|
| `c / a / x` | comment / approve / request changes |
| `e` | edit the summary |
| `enter` | submit |

**The diff**

| Key | What it does |
|---|---|
| `n / N` | next / previous file |

**One of my PRs**

| Key | What it does |
|---|---|
| `c` | have Claude resolve its merge conflicts |
| `y / d / n` | then: push the merge / see the changes / drop it |
| `v` | have Claude review it (nothing is posted) |
| `u` | the UI test of this PR |
| `r` | refresh |

**A UI test**

| Key | What it does |
|---|---|
| `t` | have Claude test it on the local stack (asks first) |
| `x` | stop the test (asks first) |
| `v, enter` | open the HTML report with the screenshots |
| `e` | edit the comment for the issue in your $EDITOR |
| `p` | post the comment: ticks the ACs, m moves the issue on (asks first) |
| `r` | check the PRs and the checkout again |

## Config file

Any flag can be set in `~/.config/pr-reviewer/config` (or under
`$XDG_CONFIG_HOME`), one `name = value` per line. Flags on the command line win.
Keep team-specific settings here rather than in the code:

```ini
# ~/.config/pr-reviewer/config
team = acme/web-team
repo = acme/shop
conventions = docs/frontend-conventions.md
conventions-file = /path/to/local/frontend-conventions.md
ui-test-url = https://app.example.local
ui-test-dir = /path/to/checkout/running/the/stack
ui-test-notes = /path/to/ui-test-notes.md
ui-test-team = /path/to/team-repo-with-openspec
test-board = acme/12
test-status = Ready for testing
in-test-status = In Test
tested-status = Ready for deployment
```

## To review

![A review with its comments, about to be submitted](docs/review.svg)

- **Search:** typing filters the list (title, author, repo, number). Enter runs a
  GitHub search within `-repo`, or the team's org. Qualifiers like `author:x` work.
- **Team:** authors in `-team` are shown in blue; `t` cycles between all PRs, your
  team's, and those you approved.
- **Approved:** PRs you approved say `✓ approved`. The "Approved" filter
  lists all your approved PRs that are still open, also those no longer in the
  list because your review isn't requested anymore. `review dismissed` means it
  needs your review again (usually after a push), `approved, new commits` that
  your approval still counts but the PR changed since.
- **Review:** opening a PR shows its stored review, or has Claude write one. It
  starts with a short overview of what the PR changes and why, for you only. A
  warning shows when commits were pushed after it; `R` runs it again.
- **Frontend conventions:** with `-conventions <path>`, if a PR touches
  `.tsx`/`.jsx`/`use-*.ts`, that file from the PR's base branch is added to the
  review (falls back to `-conventions-file`). Only important violations are
  flagged, tagged with the `conventions` topic.
- **Linked issues:** issues the PR closes (`Closes #123`) are loaded so the
  reviewer can check the PR against their acceptance criteria.
- **Challenger:** blocking, critical and high findings get a second, fresh
  Claude pass that tries to refute them. Refuted findings are hidden (`x` shows
  them), unresolved ones become non-blocking, and the verdict drops from request
  changes to comment if nothing blocks anymore.
- **Posting:** nothing is posted until you confirm it. `p` posts one comment, `S`
  submits the ticked ones as one GitHub review (comment, approve or request
  changes) with an optional summary. Comments with a file and line go inline on
  the reviewed commit. If GitHub rejects the line, a single comment falls back to
  a normal PR comment ending in `file:line`; in a review it goes into the body.
- **Comment format:** matches the [Pullpo Conventional Comments extension](https://github.com/pullpo-io/conventional-comments)
  the team uses, so posted comments look the same as hand-written ones and the
  extension recognises them: its badge style by default, or
  `issue(blocking): subject` with `-cc-style plain`. One decoration per comment
  (`blocking`, `non-blocking`, `if-minor`); topics such as `security` or
  `pre-existing` are shown but not posted.
- **Signature:** a small owl that links to this repo ends each comment posted
  on its own, and each submitted review once (on the review body, not on every
  inline comment in it). It is added when posting, so it doesn't appear in the
  editor.
- **Watch mode:** with `watch = 10m`, the app checks that often, while it is open,
  for open, non-draft PRs by `-team` members (not you) in `-repo`, or else the
  team's org. New ones are reviewed in the background, one at a time, with a
  desktop notification. Nothing is posted. On startup it also catches PRs opened
  in the last 24h that have no review yet. Off by default: each review uses your
  Claude plan.
- **Slack:** with `slack-channels = C0123ABCD,C0456EFGH` (channel IDs: open
  the channel's details, the ID is at the bottom), the app reads those channels
  every minute. A PR linked in a new message is reviewed in the background the
  same way, with a desktop notification, if it is open, not yours, in the
  team's org (when `-team` is set) and not reviewed yet. Replies in threads are
  not read, and link previews are skipped (the PR description they show may
  link other PRs). On startup it looks back 24h. It needs a token from a Slack
  app with the `channels:history` scope (and `groups:history` for private
  channels): a user token (`xoxp-…`) reads every channel you are in, a bot
  token (`xoxb-…`) only the channels the bot was invited to. Put it in
  `~/.config/pr-reviewer/slack-token` (`-slack-token-file`) or `$SLACK_TOKEN`,
  never in the config file.

## My PRs

![Your open pull requests and what each still needs](docs/my-prs.svg)

- **The list:** your open PRs within `-repo`, or else the team's org, those that
  can merge first. Opening one shows its checklist and its unresolved review
  threads. `v` has Claude review it like a teammate would; nothing is posted on
  your own PRs.
- **Merge conflicts:** `c` on a PR with conflicts merges its base branch into it,
  in a temporary checkout of your local clone (`-clones`), so your own checkout
  isn't touched. Claude decides each conflict and can only read; the app applies
  that and commits the merge. You see what was kept and why, and what Claude
  wasn't sure of; `d` shows the changes. Nothing is pushed before you press `y`,
  and commits pushed to the PR meanwhile are never overwritten. The merge isn't
  compiled or tested locally: the PR's checks do that. Conflicts in binary files
  are left to you.

  ![Resolved merge conflicts, waiting to be pushed](docs/conflicts.svg)

- **Merge requirements:** each of your PRs says what it still needs before it
  can merge (`needs …` in the list, the full checklist on its page), or `✓ ready to merge`
  once GitHub would merge it: no conflicts, required checks passed and every
  rule met. What it needs review-wise: approvals
  against the number the base branch's rule asks for, change requests, and
  unresolved threads if the rule requires them resolved. For code owners, the
  PR's files are grouped by the CODEOWNERS line that owns them (from the base
  branch). Any one owner on a line is enough, even though GitHub lists them all
  as requested, so the app names the smallest set of teams that covers every
  open line. Approvals count for a team the way GitHub counted them ("on behalf
  of"). The rule comes from branch protection when you can read it, else from
  the repo's rulesets, including ones in evaluate mode. With neither (a PR
  stacked on a feature branch, say), GitHub's review decision is used.

## To test

![The UI test of an issue](docs/ui-test.svg)

The HTML report of that test:

![The HTML report with a screenshot of each check](docs/report.png)

- **Issues:** with `test-board = acme/12` and `test-status = Ready for testing`,
  the view lists the open issues in that Status column of the
  GitHub project board (`gh auth refresh -s read:project` once, so `gh` can
  read boards). With `in-test-status = In Test`, issues in that column stay
  listed if they are assigned to you. Opening one shows the PRs that reference it (`#n` or a link in
  their title or description) and whether the `-ui-test-dir` checkout has
  them. A PR merged into the default branch but not in the checkout blocks the
  test (pull first). An open PR that isn't checked out doesn't: what it builds
  is reported as missing. `t` then runs the team's
  `/test-me` workflow without questions: every AC example, and with
  `-ui-test-team` pointing at the team repo, the scenarios of the issue's
  OpenSpec change (the one whose `proposal.md` links the issue) and the
  `ui-testing` skill's references. Each check shows its `AC-n.m`.
  Besides the report, the app writes the comment for the issue in the team's
  format (AC table, Missing, Note). Edit it with `e` if you disagree, then post
  it with `p`. Posting also ticks the ACs that the comment says passed in the
  issue's description (`- [ ] **AC-1** …`, once all its `AC-1.m` examples pass;
  nothing is unticked). With `tested-status = Ready for deployment`, it can also
  move the issue to that column (`gh auth refresh -s project` once): that is on
  when every AC passes and nothing is missing, and `m` changes it. Claude can't run commands here, so migrations a PR ships aren't run for
  it: it names them when a check fails on them. The instructions are in
  `internal/uitest/issue.md`.
- **PRs:** with `-ui-test-url` and `-ui-test-dir`, PRs of the repo in
  `-ui-test-dir` can be tested: `u` on a PR, then `t`. Check the PR out there
  first (`gh pr checkout N`) and let the stack rebuild: the app refuses to start
  when the checkout doesn't contain the PR head, or the URL doesn't answer.
  Claude then turns the PR and the acceptance criteria of its linked issues
  into checks, and runs them in a Playwright browser window you can watch
  (`npx @playwright/mcp`, so Node must be on your PATH; the Chromium build it
  needs is downloaded before the test if it's missing). It restores any data
  it changes and switches off emails. The result is one HTML page with the
  screenshots in it (`v`): every check, failed ones first, with what was expected
  and seen and what to look for in each screenshot, steps to repeat the test by
  hand, and what was cleaned up. One test runs at a time and can be stopped
  (`x`); the last report per PR is kept, as `report.html` next to its
  screenshots. `-ui-test-notes` points at a file that tells
  Claude how to log in and which venue or seed data to use. The tester's
  instructions are in `internal/uitest/prompt.md`.

## Good to know

- **Plan usage:** the header shows how much of your Claude 5-hour and weekly
  limits is left, as reported by the last `claude` call.
- **Storage:** reviews, test reports and plan usage are kept in one SQLite file
  (`-store`, default `~/Library/Caches/pr-reviewer/pr-reviewer.db` on macOS), a
  table per kind with each record as JSON: `sqlite3 pr-reviewer.db "select key,
  json_extract(data, '$.verdict') from reviews"`. Test reports and their
  screenshots go in `ui-tests/` next to it, the log in `pr-reviewer.log`. The app
  can be open in several windows: each sees what the others posted.
- **Stopping:** quitting stops running reviews and tests cleanly, ending their
  `claude` process and removing their checkout. Checkouts left behind by a hard
  kill are removed at the next start, once they are 20 minutes old.
- **Instructions for Claude:** `prompt.md` and `conflicts.md` in
  `internal/review/`, and `prompt.md`
  (PRs) and `issue.md` (issues) in `internal/uitest/`. They are embedded at build
  time.
- **Screenshots:** the ones here show made-up data. After changing a screen, draw
  them again with `SCREENSHOTS=$PWD/docs go test ./internal/tui -run
  TestScreenshots`.

## Code layout

```
main.go, config.go     flags, config file and wiring
internal/github/       everything that talks to GitHub, through the gh CLI
internal/db/           the SQLite database: a table of JSON records per kind
internal/claude/       running the claude CLI, and the plan usage it reports
internal/review/       reviewing a PR: prompts, challenger, comment format,
                       checkout of the PR head, stored reviews, posting; and
                       resolving merge conflicts
internal/watch/        auto-reviewing new team PRs and PRs linked in Slack
internal/uitest/       testing a PR, or an issue with its PRs, in a browser on
                       your local stack, and the HTML report
internal/prlist/       the PRs to review and your own, their filters, and whether
                       yours can merge
internal/totest/       the issues to test on the board, and posting a test's
                       comment (ticking ACs, moving the issue)
internal/tui/          the terminal UI
```

`github`, `db` and `claude` (which uses `db`) don't depend on the rest; `review`
and `uitest` build on them, `watch` and `prlist` on `review`, `totest` on
`uitest`, and `tui` on all of these except `watch`.
