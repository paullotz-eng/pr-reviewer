package circleci

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const wf = "e4ccf392-5177-4769-996d-180552eba7a5"

func TestWorkflow(t *testing.T) {
	for url, want := range map[string]string{
		"https://app.circleci.com/workflow/" + wf + "/job/x":                     wf,
		"https://app.circleci.com/workflow/" + wf + "?utm_source=x":              wf,
		"https://app.circleci.com/pipelines/github/acme/shop/12/workflows/" + wf: wf,
		"https://evil.example/workflow/" + wf:                                    "",
		"https://github.com/acme/shop/actions/runs/1":                            "",
	} {
		if got := Workflow(url); got != want {
			t.Errorf("Workflow(%s) = %q, want %q", url, got, want)
		}
	}
}

func TestFailed(t *testing.T) {
	var rerun string
	status, failedFlag := "failed", "true"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Header.Get("Circle-Token") == "secret") == (r.URL.Path == "/signed") {
			t.Errorf("%s: token sent = %v", r.URL.Path, r.URL.Path == "/signed")
		}
		switch r.URL.Path {
		case "/api/v2/workflow/" + wf + "/job":
			fmt.Fprint(w, `{"items":[{"name":"lint","status":"success","job_number":1},{"name":"unit","status":"failed","job_number":2,"project_slug":"gh/acme/shop"}]}`)
		case "/api/v2/project/gh/acme/shop/2/tests":
			fmt.Fprint(w, `{"items":[{"name":"adds","file":"a_test.ts","message":"want 2","result":"failure"},{"name":"fine","result":"success"}]}`)
		case "/api/v1.1/project/github/acme/shop/2":
			fmt.Fprintf(w, `{"steps":[{"actions":[{"name":"setup","failed":null}]},{"actions":[{"name":"yarn test","status":"%s","failed":%s,"output_url":"%s/signed"}]}]}`, status, failedFlag, srv.URL)
		case "/signed":
			fmt.Fprint(w, `[{"message":"1 failed"}]`)
		case "/api/v2/workflow/" + wf + "/rerun":
			rerun = r.Method
			w.WriteHeader(http.StatusAccepted)
		default:
			t.Errorf("unexpected call %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	c := &Client{Token: "secret", Host: srv.URL}
	jobs, err := c.Failed(t.Context(), wf)
	if err != nil || len(jobs) != 1 || jobs[0].Name != "unit" || !strings.Contains(jobs[0].Log, "want 2") || !strings.Contains(jobs[0].Log, "\"yarn test\" ended as failed:\n1 failed") {
		t.Errorf("got %+v, %v", jobs, err)
	}
	// A step that timed out isn't marked as failed. Nor may any be marked at all.
	for _, status = range []string{"timedout", "success"} {
		failedFlag = "null"
		jobs, err := c.Failed(t.Context(), wf)
		if err != nil || len(jobs) != 1 || !strings.Contains(jobs[0].Log, "ended as "+status+":\n1 failed") || strings.Contains(jobs[0].Log, "setup") {
			t.Errorf("%s: got %+v, %v", status, jobs, err)
		}
	}
	if err := c.Rerun(t.Context(), wf); err != nil || rerun != "POST" {
		t.Errorf("rerun: %q, %v", rerun, err)
	}
	if _, err := (&Client{}).Failed(t.Context(), wf); !errors.Is(err, ErrNoToken) {
		t.Errorf("without a token: %v", err)
	}
}
