<p align="center"><img src="avatar.svg" width="128" alt="pr-reviewer owl"></p>

# pr-reviewer

Local web app: list open PRs → click one → Claude reviews it → edit the suggested
[Conventional Comments](https://conventionalcomments.org), then post them one by
one or submit them together as a GitHub review with a verdict. Two more views
cover your own work: **My PRs** (self-review, and answering review threads) and
**Standup** (a note of what you did since the previous working day).

Requires `gh` (authenticated) and `claude` on your PATH. The Go dependencies are
[modernc.org/sqlite](https://modernc.org/sqlite) (pure Go, so no cgo) and, for the
terminal UI, [Bubble Tea](https://charm.land/bubbletea). The web
frontend is Go templates in `internal/web/`, swapped in by [htmx](https://htmx.org)
(vendored and embedded in the binary).

```sh
go build -o pr-reviewer . && ./pr-reviewer             # PRs where your review is requested
./pr-reviewer -repo acme/shop                          # newest open PRs in one repo
./pr-reviewer -model opus -limit 50 -addr 127.0.0.1:7777 -no-open
./pr-reviewer -team acme/web-team                       # tag and auto-review a team's PRs
./pr-reviewer tui                                       # in the terminal, see below
./pr-reviewer -h                                        # all flags
```

### In the terminal

`./pr-reviewer tui` (plus any flags) is the same app in your terminal, with the
same config file: **To review** (the list, Claude's review, editing and posting
its comments, the diff) and **My PRs** (which can merge, what the others still
need, their open threads). Standup, answering threads and UI tests are only in
the web app.

Both can run at the same time: they share the stored reviews, so what one posts
shows as posted in the other. The terminal app doesn't watch for new PRs
(`-watch`, Slack) or make the startup call that reads your plan usage; it logs to
`tui.log` next to the database. Comments open in `$VISUAL` or `$EDITOR`. Press
`?` for the shortcuts:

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
| `tab, 1 / 2` | switch between To review and My PRs |
| `enter, l, →` | open the PR |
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
| `v` | have Claude review it (nothing is posted) |
| `r` | refresh |

### Config file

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

- **Search:** typing filters the list (title, author, repo, number). Enter runs a
  GitHub search within `-repo`, or the team's org. Qualifiers like `author:x` work.
- **Team:** authors in `-team` are shown in blue.
  "My team" hides the rest.
- **Approved:** PRs you approved say `✓ approved`. The "Approved" filter
  lists all your approved PRs that are still open, also those no longer in the
  list because your review isn't requested anymore. `review dismissed` means it
  needs your review again (usually after a push), `approved, new commits` that
  your approval still counts but the PR changed since.
- **Sort and date filters:** sort by last update or creation, and show only PRs
  created or updated in the last 24h / 7 / 30 / 90 days. Remembered across visits.
- **Frontend conventions:** with `-conventions <path>`, if a PR touches
  `.tsx`/`.jsx`/`use-*.ts`, that file from the PR's base branch is added to the
  review (falls back to `-conventions-file`). Only important violations are
  flagged, tagged with the `conventions` topic.

- **Linked issues:** issues the PR closes (`Closes #123`) are loaded so the
  reviewer can check the PR against their acceptance criteria.
- **Watch mode:** every 10 minutes (`-watch 2m` to change, `-watch 0` to turn
  off) the app checks for open, non-draft PRs by `-team` members (not you) in
  `-repo`, or else the team's org. New ones are reviewed in the background, one
  at a time, and you get a desktop notification with the verdict. Nothing is
  posted. On startup it also catches PRs opened in the last 24h that have no
  review yet. The PR list refreshes every minute and shows `reviewing…` or the
  stored verdict.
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
- **Challenger:** blocking, critical and high findings get a second, fresh
  Claude pass that tries to refute them. Refuted findings are hidden (expand
  "refuted by the challenger" to see them), unresolved ones become non-blocking,
  and the verdict drops from request changes to comment if nothing blocks anymore.

- **Signature:** a small owl that links to this repo ends each comment posted
  on its own, and each submitted review once (on the review body, not on every
  inline comment in it). It is added when posting, so it doesn't appear in the
  editor.

- **Overview:** each review starts with a short summary of what the PR changes
  and why, above the verdict. It is for you only and is not posted.

- **UI test:** with `-ui-test-url` and `-ui-test-dir`, PRs of the repo in
  `-ui-test-dir` get a **Test on local stack** button. Check the PR out there
  first (`gh pr checkout N`) and let the stack rebuild: the app refuses to start
  when the checkout doesn't contain the PR head, or the URL doesn't answer.
  Claude then turns the PR and the acceptance criteria of its linked issues
  into checks, and runs them in a Playwright browser window you can watch
  (`npx @playwright/mcp`, so Node must be on your PATH; the Chromium build it
  needs is downloaded before the test if it's missing). It restores any data
  it changes and switches off emails. You get a check/expected/observed
  table with a screenshot of what the PR changed for each check (click to
  enlarge), steps to repeat the test by hand, and what was cleaned up. One test
  runs at a time and can be stopped; the last report per PR is kept, and
  screenshots go next to it. `-ui-test-notes` points at a file that tells
  Claude how to log in and which venue or seed data to use. The tester's
  instructions are in `internal/uitest/prompt.md`.

- **To test:** with `test-board = acme/12` and `test-status = Ready for testing`,
  the **To test** view lists the open issues in that Status column of the
  GitHub project board (`gh auth refresh -s read:project` once, so `gh` can
  read boards). With `in-test-status = In Test`, issues in that column stay
  listed if they are assigned to you. Opening one shows the PRs that reference it (`#n` or a link in
  their title or description) and whether the `-ui-test-dir` checkout has
  them. A PR merged into the default branch but not in the checkout blocks the
  test (pull first). An open PR that isn't checked out doesn't: what it builds
  is reported as missing. **Test on local stack** then runs the team's
  `/test-me` workflow without questions: every AC example, and with
  `-ui-test-team` pointing at the team repo, the scenarios of the issue's
  OpenSpec change (the one whose `proposal.md` links the issue) and the
  `ui-testing` skill's references. Each check shows its `AC-n.m`.
  Afterwards a carousel shows the screenshots one at a time: the AC and check,
  what to look for in it (Claude writes this per screenshot), and what was
  expected and seen. **Looks right** or **Not right** (with a note on what's
  wrong) moves on to the next unchecked one; ← → browse, `a` approves, `r`
  jumps to the note and Enter rejects. Your verdicts set the AC rows of the
  comment for the issue, which the app writes in the team's format (AC table,
  Missing, Note): one rejected screenshot fails the AC with your note, all
  approved pass it, marked "checked by hand". Edit the comment last, then
  **Post on the issue**. Nothing is posted before you click. Posting
  also ticks the ACs that passed in the issue's description (`- [ ] **AC-1** …`,
  once all its `AC-1.m` examples pass; nothing is unticked). With
  `tested-status = Ready for deployment`, posting also moves the issue to that
  column (`gh auth refresh -s project` once). The checkbox next to the button is
  ticked when every AC passes and nothing is missing; change it as you
  like. Claude can't run commands here, so migrations a PR ships aren't run for
  it: it names them when a check fails on them. The instructions are in
  `internal/uitest/issue.md`.
- **Plan usage:** the sidebar shows how much of your Claude 5-hour and weekly
  limits is left, as reported by the last `claude` call (hover for the reset
  time). It is read once at startup with a tiny haiku call, then updated after
  each review, and kept across restarts.

- **My PRs:** your open PRs (`author:@me`, within `-repo`, or else the team's
  org), with their review decision and a count of unresolved review threads.
  Opening one doesn't start a review: **Self-review** runs the normal reviewer,
  and since GitHub doesn't let you approve or request changes on your own PR,
  only a comment is offered. Above it, each unresolved thread has **Draft an
  answer**: Claude reads the thread and the PR head (in the same temporary,
  read-only checkout the reviewer uses) and says whether the comment is right,
  proposes the change as a unified diff (with a copy button, never applied to
  any working tree), and drafts a reply. Edit the reply, then **Post reply**
  and, if you like, **Resolve thread**. Drafts are kept on disk; a warning
  shows when someone commented after the draft. The instructions are in
  `internal/review/address.md`.

- **Merge requirements:** each of your PRs says what it still needs before it
  can merge (`needs …` in the list, details on its page), or `✓ ready to merge`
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

- **Standup:** collects your GitHub activity since the start of the previous
  working day (Monday looks back to Friday) from your events (pushes, PRs
  opened, merged or closed, reviews, comments) and PR searches (authored, and
  reviewed by you) within `-repo`, or else the team's org. Pushes are folded
  into their PR and repeats are counted. A cheap model (`-standup-model`,
  default `haiku`) writes a plain-text note: Yesterday by PR or issue, Today
  (a guess from your open PRs and drafts) and Blockers (PRs waiting for review
  for 2+ days, changes requested). Edit and copy it; nothing is posted. The
  activity it was written from is listed under it. Pick another start date, or
  "since last standup". Notes are cached per start date for 30 days;
  **Regenerate** writes a fresh one. GitHub's events API only returns your last
  300 events of the last 90 days, and can lag by minutes to hours; searches fill
  in what it misses, and a warning shows when the range was cut. The
  instructions are in `internal/standup/prompt.md`.

- **Comment format:** matches the [Pullpo Conventional Comments extension](https://github.com/pullpo-io/conventional-comments)
  the team uses, so posted comments look the same as hand-written ones and the
  extension recognises them: its badge style by default, or
  `issue(blocking): subject` with `-cc-style plain`. One decoration per comment
  (`blocking`, `non-blocking`, `if-minor`); topics such as `security` or
  `pre-existing` are shown in the app but not posted.

- Comments are sorted by severity (critical → info), then importance (10 → 1).
- **Posting:** nothing is posted until you click. **Edit** opens the exact text
  that will be posted. **Post now** posts one comment. Tick comments and
  **Submit review** to post them as one GitHub review (comment, approve or
  request changes) with an optional summary.
- Comments with a file/line go inline on the reviewed commit. If GitHub rejects
  the line, a single comment falls back to a normal PR comment ending in
  `file:line`. In a review it goes into the review body.
- Reviews, posted state, thread drafts, standup notes, UI test reports and plan
  usage are kept in one SQLite file (`-store`, default
  `~/Library/Caches/pr-reviewer/pr-reviewer.db` on macOS), a table per kind
  with each record as JSON: `sqlite3 pr-reviewer.db "select key,
  json_extract(data, '$.verdict') from reviews"`. UI test screenshots go in
  `ui-tests/` next to it. JSON files from older versions are imported at the
  first start and renamed to `.imported`. "Re-run review" forces a fresh review. A
  warning shows when commits were pushed after the review.
- **Stopping:** Ctrl-C stops running reviews cleanly, ending their `claude`
  process and removing their checkout. Checkouts left behind by a hard kill
  are removed at the next start, once they are 20 minutes old.
- **Development:** `air` live-reloads with the included `.air.toml`.
- The reviewer instructions live in `internal/review/prompt.md` (embedded at
  build time). Edit and rebuild to tune the review style.

### Code layout

```
main.go, config.go     flags, config file and wiring
internal/github/       everything that talks to GitHub, through the gh CLI
internal/db/           the SQLite database: a table of JSON records per kind
internal/claude/       running the claude CLI, and the plan usage it reports
internal/review/       reviewing a PR: prompts, challenger, comment format,
                       checkout of the PR head, stored reviews; drafting
                       answers to review threads on your own PRs
internal/standup/      the standup note: working-day range, grouping your
                       activity, prompt, stored notes
internal/watch/        auto-reviewing new team PRs and PRs linked in Slack
internal/uitest/       testing a PR, or an issue with its PRs, in a browser on
                       your local stack
internal/prlist/       the PRs to review and your own, their filters, and whether
                       yours can merge
internal/tui/          the terminal UI
internal/web/          the web UI: handlers, templates/, static/ (CSS, JS, htmx)
```

`github`, `db` and `claude` (which uses `db`) don't depend on the rest; `review`, `uitest` and
`standup` build on them, and `watch` and `prlist` build on `review`. `web` and `tui`
use `prlist` and `review`; `web` also uses `uitest` and `standup`.
