package review

import (
	"slices"
	"strings"
	"testing"
)

const sampleDiff = `diff --git a/src/app.ts b/src/app.ts
index 111..222 100644
--- a/src/app.ts
+++ b/src/app.ts
@@ -10,3 +10,4 @@ function main() {
 const a = 1
-const b = 2
+const b = 3
+--already-dashed
 const c = 4
diff --git a/yarn.lock b/yarn.lock
--- a/yarn.lock
+++ b/yarn.lock
@@ -1,1 +1,1 @@
-old
+new
diff --git a/src/gone.ts b/src/gone.ts
deleted file mode 100644
--- a/src/gone.ts
+++ /dev/null
@@ -1,1 +0,0 @@
-bye
`

func TestAnnotateDiff(t *testing.T) {
	out, valid := annotateDiff(sampleDiff)
	for _, want := range []string{"   10  const a = 1", "      -const b = 2", "   11 +const b = 3", "   12 +--already-dashed", "   13  const c = 4"} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("annotated diff missing %q:\n%s", want, out)
		}
	}
	for line, want := range map[int]bool{9: false, 10: true, 11: true, 12: true, 13: true, 14: false} {
		if valid["src/app.ts"][line] != want {
			t.Errorf("valid[src/app.ts][%d] = %v, want %v", line, !want, want)
		}
	}
	if len(valid["src/gone.ts"]) != 0 {
		t.Errorf("deleted file should have no commentable lines: %v", valid["src/gone.ts"])
	}
}

func TestFilterDiff(t *testing.T) {
	kept, skipped := filterDiff(sampleDiff)
	if !slices.Equal(skipped, []string{"yarn.lock"}) {
		t.Errorf("skipped = %v", skipped)
	}
	if strings.Contains(kept, "yarn.lock") || !strings.Contains(kept, "src/app.ts") || !strings.Contains(kept, "src/gone.ts") {
		t.Errorf("wrong files kept:\n%s", kept)
	}
	for _, p := range []string{"a/__generated__/x.ts", "schema.generated.ts", "x/__snapshots__/a.test.tsx.snap", "pnpm-lock.yaml"} {
		if !generatedRe.MatchString(p) {
			t.Errorf("%s should be filtered", p)
		}
	}
	for _, p := range []string{"src/generator.ts", "src/dist-utils.ts", "UserProfile.tsx"} {
		if generatedRe.MatchString(p) {
			t.Errorf("%s should be kept", p)
		}
	}
}
