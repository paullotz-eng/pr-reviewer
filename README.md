<p align="center"><img src="avatar.svg" width="128" alt="worklist owl"></p>

# worklist

Terminal app with four views:

- **Queue:** what needs you next, from all the other views in one list.
- **To review:** list open PRs, open one, Claude reviews it, edit the suggested
  [Conventional Comments](https://conventionalcomments.org), then post them one by
  one or submit them together as a GitHub review with a verdict.
- **To test:** have Claude test an issue in a browser on your local stack, read
  the HTML report, and post the result on the issue.
- **My PRs:** which of your PRs can merge and what the others still need. Claude
  prepares answers to review threads, fixes for failed checks and resolved merge
  conflicts; you look at them and send them. Then add the PR to the merge queue.

Requires `gh` (authenticated) and `claude` on your PATH, or [another
agent](#other-agents). Written in Go, with
[Bubble Tea](https://charm.land/bubbletea) and
[modernc.org/sqlite](https://modernc.org/sqlite) (pure Go, so no cgo).

```sh
go install . && worklist                     # PRs where your review is requested
worklist -repo acme/shop                     # newest open PRs in one repo
worklist -team acme/web-team                 # also a team's PRs, tagged
worklist -model opus -limit 50
worklist -h                                  # all flags
```

![The queue: what needs you next](docs/queue.svg)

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
| `tab, 1 to 4` | switch between Queue, To review, To test and My PRs |
| `enter, l, →` | open the PR or issue |
| `r` | refresh from GitHub (also happens every minute) |

**Queue**

| Key | What it does |
|---|---|
| `enter, l, →` | open it where you can act on it |
| `z` | hide it until tomorrow, or until there is another reason |
| `x` | hide it for good, whatever the reason |
| `Z` | show or leave out what you hid; z or x there puts it back |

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
| `n` | after new commits: check your earlier findings, review only what is new |
| `R` | review everything again (asks first) |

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
| `m` | add it to the merge queue, or take it out (asks first) |
| `a` | have the agent prepare answers and changes for its review threads |
| `p` | copy a prompt with the PR number and its review threads, for your own agent session |
| `f` | have the agent look into its failed checks |
| `c` | merge its base branch; the agent resolves the conflicts |
| `y / d / n` | then: push the merge / see the changes / drop it |
| `v` | have the agent review it (nothing is posted) |
| `u` | the UI test of this PR |
| `r` | refresh |

**What the agent prepared for my PR**

| Key | What it does |
|---|---|
| `space` | tick or untick a thread: its reply and its changes |
| `e` | edit the reply in your $EDITOR |
| `d` | see the ticked changes as one commit |
| `s` | resolve the threads too, or not |
| `p` | send: push the changes, post the replies, or run flaky checks again (asks first) |
| `R` | have the agent start over |

**A UI test**

| Key | What it does |
|---|---|
| `b` | only check out the code to test (asks first) |
| `t` | have the agent check it out and test it on the local stack (asks first) |
| `x` | stop the test (asks first) |
| `v, enter` | open the HTML report with the screenshots |
| `e` | edit the comment for the issue in your $EDITOR |
| `p` | post the comment: ticks the ACs, m moves the issue on (asks first) |
| `r` | check the PRs and the checkout again |

## Commands for agents and scripts

With a command, the app prints JSON instead of opening, so an agent can work with the
same queue, reviews and tests:

```sh
worklist queue                    # what needs you next; also: reviews, mine, issues
worklist test 388                 # UI-test an issue or PR, and wait for the result
worklist status                   # the test that runs now; stop stops it
worklist report 388               # the last test
worklist post 388 -move           # shows the comment; -yes posts it
worklist review acme/shop#412     # the stored review; -run writes one
worklist submit 412 -event comment -comments 0,2   # shows it; -yes submits it
worklist help                     # all of them
```

What changes GitHub only shows what it would do until you add `-yes`. A failed command
prints `{"error": …}` and exits with 1. A test shows in an open app too, which can stop it
and notifies you when it's done; the same goes the other way around. Merge conflicts,
review threads and failed checks are only in the app: you look at those before they're sent.

There is no MCP server: any agent with a shell can run these.

## On your phone

```sh
worklist serve                                 # shows a QR code: scan it, and you're logged in
worklist -serve-addr 127.0.0.1:7788 serve      # only for this computer, or a proxy on it
```

The same queue, reviews, PRs and test reports, made for a phone screen. You can have a PR
reviewed, read its diff, edit and submit the review, hide queue items, and join or leave the
merge queue. Starting UI tests, posting their comment, and fixes for your own PRs stay in the
terminal.

- **Network:** the phone has to be on the same network, and the computer awake. The connection
  isn't encrypted, and the app shows private code and acts as you on GitHub: only use it on a
  network you trust, or put a proxy with HTTPS in front of it.
- **Home screen:** Share → Add to Home Screen. The installed app may ask for the login code
  once; it is printed below the QR code. The page that says the server can't be reached only
  works over HTTPS.
- **Login:** the code is in `serve-code` next to the database, and stays the same. Delete the
  file and restart to log every phone out.
- **Data:** the lists refresh while you look at them, not in between. Nothing of your PRs is
  stored on the phone.

## Config file

Any flag can be set in `~/.config/worklist/config` (or under
`$XDG_CONFIG_HOME`), one `name = value` per line. Flags on the command line win.
Keep team-specific settings here rather than in the code:

```ini
# ~/.config/worklist/config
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
todo-status = To do
in-progress-status = In Progress
in-progress-limit = 3
```

## Other agents

This README says Claude, the default. Any coding agent can do the work:

| Config | Uses | UI tests |
|---|---|---|
| `agent = claude` | the [claude CLI](https://claude.com/claude-code) | yes |
| `agent = pi` | [pi](https://pi.dev), so any model it knows, with `model = provider/id` | yes |
| `agent = codex` | [codex](https://github.com/openai/codex), in its read-only sandbox | no |
| `agent-command = …` | any shell command: it runs in the checkout, gets the prompt on stdin and prints the answer | no |

All of them only read: the app itself makes every change. For your own command
that is up to you, so give it read-only tools. Agents without a way to ask for
JSON get the schema in the prompt, and a second try if the answer doesn't match.
The instructions were written for Claude; other models may review differently.
The plan usage in the header is only known for Claude.

## Queue

The first view ranks what you can do something about, and says why it is there.
Within a rank, the PR that is open longest comes first:

1. Your team's PRs that nobody reviewed yet
2. Your team's PRs where your approval was dismissed
3. PRs of yours that one key moves on: ready to merge, dropped out of the merge
   queue, or only behind their base branch
4. PRs of yours with failed checks or merge conflicts
5. PRs of yours with unresolved threads or requested changes
6. Your team's PRs that someone reviewed, but that aren't approved yet
7. Other PRs that nobody reviewed yet, or where your approval was dismissed
8. Issues to test that someone else solved
9. Issues to start, if you have none in progress
10. Other PRs that someone reviewed already
11. PRs that don't need you to merge: they have their approvals, or got new commits
    since you approved
12. Issues to start, if you have one in progress already

Issues to start are those in the board's `todo-status` column that are yours or
nobody's. They are only there while fewer than `in-progress-limit` assigned issues are
in `in-progress-status`. Enter opens them on GitHub.

Reviews by bots and by the author don't count. If GitHub doesn't say who reviewed a
PR, it ranks as not reviewed.

What waits for someone else isn't there: your PRs that only miss an approval,
issues solved by a PR of yours (To test still lists them), drafts, and PRs you posted a review on or approved. PRs to review
without an update for 7 days are only counted; your own always stay. A line disappears when it is dealt with;
`z` hides it until tomorrow, or until there is another reason for it; `x` hides it
until you put it back.

## To review

![The list of pull requests to review](docs/to-review.svg)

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
  warning shows when commits were pushed after it: `n` checks which of the
  earlier findings are settled and reviews only what is new, `R` reviews
  everything again.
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
- **Learning:** the app remembers which findings you leave out when you submit a
  review and how you reword the ones you post. The next reviews see the latest 30
  of each, to raise less of what you drop and to sound more like you; never for
  bugs, security or data loss. `learn = false` turns it off, and `sqlite3
  worklist.db "delete from feedback"` forgets it all.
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
  `~/.config/worklist/slack-token` (`-slack-token-file`) or `$SLACK_TOKEN`,
  never in the config file.

## My PRs

![Your open pull requests and what each still needs](docs/my-prs.svg)

- **The list:** your open PRs within `-repo`, or else the team's org, those that
  can merge first. Opening one shows its checklist and its unresolved review
  threads. `v` has Claude review it like a teammate would; nothing is posted on
  your own PRs.
- **Merge conflicts, or behind its base:** `c` merges the base branch into the PR,
  in a temporary checkout of your local clone (`-clones`), so your own checkout
  isn't touched. Claude decides each conflict and can only read; the app applies
  that and commits the merge. You see what was kept and why, and what Claude
  wasn't sure of; `d` shows the changes. Nothing is pushed before you press `y`,
  and commits pushed to the PR meanwhile are never overwritten. The merge isn't
  compiled or tested locally: the PR's checks do that. Conflicts in binary files
  are left to you.

  ![Resolved merge conflicts, waiting to be pushed](docs/conflicts.svg)

- **Review threads:** `a` has Claude check each unresolved thread against the code
  and prepare a reply, and the change if the reviewer is right. Untick what you
  don't want (its change goes too), edit the replies, look at the commit with `d`,
  then `p` pushes it, posts the replies and, with `s`, resolves the threads.
  Threads where you had the last word start unticked. If a thread got a new comment
  meanwhile, nothing is sent. To do it in your own agent session instead, `p` copies
  a prompt with the PR and its threads (the terminal must allow OSC 52).
- **Failed checks:** `f` has Claude read the logs and say whether the PR causes the
  failure, the base branch does, or it's flaky. `p` then pushes the fix or runs
  the failed jobs again. It reads GitHub Actions and CircleCI logs. CircleCI needs a
  [personal API token](https://app.circleci.com/settings/user/tokens) in
  `~/.config/worklist/circleci-token` or `$CIRCLE_TOKEN`.
- **Merge queue:** `m` adds the PR to its base branch's merge queue, or has it join
  by itself as soon as it can merge; `m` again takes it out. The app never
  merges directly: without a merge queue it refuses.
- **Notifications:** while the app is open, a desktop notification tells you when a
  PR of yours can merge, leaves the merge queue, fails its checks, or gets a
  review or a new thread, and when a UI test or a proposal is ready.
  `notify = false` turns them off.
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
  them. `t` gets the code there if needed, then runs the team's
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
- **Getting the code there:** if the `-ui-test-dir` checkout doesn't have what `t`
  tests, it is checked out first: a PR's branch, or for an issue the branch of its
  open PR (the newest of several), else the latest default branch. If that branch
  is too old to have the issue's merged PRs, the default branch is tested, and what
  the open PR builds is reported as missing. Uncommitted changes go into the git
  stash (`git stash pop` brings them back). The test then waits until the stack
  has answered for half a minute without an error. It doesn't install packages or
  run migrations. `b` only does the checkout.
- **PRs:** with `-ui-test-url` and `-ui-test-dir`, PRs of the repo in
  `-ui-test-dir` can be tested: `u` on a PR, then `t`. The app refuses to start when the URL doesn't answer.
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
  Claude how to log in and which venue or seed data to use. If your stack writes
  emails somewhere instead of sending them, say there where, and how to trigger one:
  then it checks emails too. The tester's
  instructions are in `internal/uitest/prompt.md`.

## Good to know

- **Plan usage:** the header shows how much of your Claude 5-hour and weekly
  limits is left, as reported by the last `claude` call.
- **Storage:** reviews, test reports and plan usage are kept in one SQLite file
  (`-store`, default `~/Library/Caches/worklist/worklist.db` on macOS), a
  table per kind with each record as JSON: `sqlite3 worklist.db "select key,
  json_extract(data, '$.verdict') from reviews"`. Test reports and their
  screenshots go in `ui-tests/` next to it, the log in `worklist.log`. The app
  can be open in several windows: each sees what the others posted.
- **Starting:** the lists show as they were last time, until they are refreshed. The
  header says so when they are older than 5 minutes, for example offline.
- **Rate limit:** GitHub allows 5000 GraphQL points an hour, shared by all tools with
  your login; a refresh takes a handful. Once they are used up, the app shows the last
  lists and the time GitHub takes requests again, and refreshes from then on.
- **Stopping:** quitting stops running reviews and tests cleanly, ending their
  `claude` process and removing their checkout. Checkouts left behind by a hard
  kill are removed at the next start, once they are 20 minutes old.
- **Instructions for the agent:** the `.md` files in `internal/review/`, and `prompt.md`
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
internal/agent/        running the agent: claude, pi, codex or a command, and the
                       plan usage claude reports
internal/circleci/     logs of failed CircleCI jobs, and running them again
internal/review/       reviewing a PR: prompts, challenger, comment format,
                       checkout of the PR head, stored reviews, posting; and
                       changes to your own PRs: merge conflicts, review threads
                       and failed checks
internal/watch/        auto-reviewing new team PRs and PRs linked in Slack
internal/uitest/       testing a PR, or an issue with its PRs, in a browser on
                       your local stack, and the HTML report
internal/prlist/       the PRs to review and your own, their filters, and whether
                       yours can merge
internal/queue/        ranking what needs you next, from all of these
internal/totest/       the issues to test on the board, and posting a test's
                       comment (ticking ACs, moving the issue)
internal/tui/          the terminal UI
internal/cli/          the commands for agents and scripts
internal/web/          the app for your phone: a small server, its pages and the PWA
```

`github`, `circleci`, `db`, and `agent` (which uses `db`) don't depend on the rest; `review`
and `uitest` build on them, `watch` and `prlist` on `review`, `totest` on
`uitest`, `queue` on `prlist` and `totest`, and `tui`,
`web` and `cli` on all of these except `watch`.
