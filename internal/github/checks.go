package github

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Check is a check that failed on a PR's last commit.
type Check struct {
	Name     string
	URL      string
	Output   string // what the check itself reported, may be empty
	Required bool

	RunID, JobID int64 // of GitHub Actions, or 0
}

const checksQuery = `query($owner: String!, $name: String!, $n: Int!) {
  repository(owner: $owner, name: $name) { pullRequest(number: $n) {
    commits(last: 1) { nodes { commit { statusCheckRollup { contexts(first: 100) { nodes {
      __typename
      ... on CheckRun { name conclusion detailsUrl databaseId title summary text isRequired(pullRequestNumber: $n)
        checkSuite { workflowRun { databaseId } } }
      ... on StatusContext { context state targetUrl description isRequired(pullRequestNumber: $n) }
    } } } } } }
  } }
}`

// FailedChecks returns the checks that failed on a PR's last commit.
func FailedChecks(ctx context.Context, repo string, n int) ([]Check, error) {
	owner, name, _ := strings.Cut(repo, "/")
	var data json.RawMessage
	if err := graphql(ctx, checksQuery, map[string]any{"owner": owner, "name": name, "n": n}, &data); err != nil {
		return nil, err
	}
	return parseFailedChecks(data)
}

func parseFailedChecks(data []byte) ([]Check, error) {
	type node struct {
		Name, Conclusion, DetailsURL, Title, Summary, Text string // CheckRun
		DatabaseID                                         int64
		CheckSuite                                         struct{ WorkflowRun *struct{ DatabaseID int64 } }
		Context, State, TargetURL, Description             string // StatusContext
		IsRequired                                         bool
	}
	var res struct {
		Repository struct {
			PullRequest struct {
				Commits struct {
					Nodes []struct {
						Commit struct {
							StatusCheckRollup *struct{ Contexts struct{ Nodes []node } }
						}
					}
				}
			}
		}
	}
	if err := json.Unmarshal(data, &res); err != nil {
		return nil, err
	}
	var failed []Check
	for _, c := range res.Repository.PullRequest.Commits.Nodes {
		if c.Commit.StatusCheckRollup == nil {
			continue
		}
		for _, n := range c.Commit.StatusCheckRollup.Contexts.Nodes {
			if !slices.Contains([]string{"FAILURE", "ERROR", "TIMED_OUT", "STARTUP_FAILURE"}, n.Conclusion+n.State) {
				continue
			}
			check := Check{Name: n.Name + n.Context, URL: n.DetailsURL + n.TargetURL, Required: n.IsRequired}
			check.Output = strings.TrimSpace(strings.Join([]string{n.Title, n.Summary, n.Text, n.Description}, "\n"))
			if n.CheckSuite.WorkflowRun != nil {
				check.RunID, check.JobID = n.CheckSuite.WorkflowRun.DatabaseID, n.DatabaseID
			}
			failed = append(failed, check)
		}
	}
	return failed, nil
}

// JobLog returns the log of a GitHub Actions job's failed steps.
func JobLog(ctx context.Context, repo string, jobID int64) (string, error) {
	out, err := gh(ctx, nil, "run", "view", "-R", repo, "--job", strconv.FormatInt(jobID, 10), "--log-failed")
	return string(out), err
}

// RerunFailed runs the failed jobs of a GitHub Actions run again.
func RerunFailed(ctx context.Context, repo string, runID int64) error {
	_, err := gh(ctx, nil, "run", "rerun", strconv.FormatInt(runID, 10), "-R", repo, "--failed")
	return err
}

// CompareDiff returns what head changes since it left base, as a PR between
// them would show it.
func CompareDiff(ctx context.Context, repo, base, head string) (string, error) {
	out, err := gh(ctx, nil, "api", "-H", "Accept: application/vnd.github.diff", fmt.Sprintf("repos/%s/compare/%s...%s", repo, base, head))
	return string(out), err
}
