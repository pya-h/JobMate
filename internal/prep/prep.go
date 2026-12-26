// Package prep generates strictly practice-only, self-contained offline
// assessment study guides and interactive HTML tutorials (zero external assets).
package prep

import (
	"encoding/json"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Question represents a single offline multiple-choice practice question.
type Question struct {
	Topic       string   `json:"topic"`
	Prompt      string   `json:"prompt"`
	Options     []string `json:"options"`
	AnswerIndex int      `json:"answer_index"`
	Explanation string   `json:"explanation"`
}

// Input configures prep-pack generation for an application bundle.
type Input struct {
	Slug        string
	Company     string
	Role        string
	Skills      []string
	Assessments []string
	GeneratedAt time.Time
}

// Result reports written offline prep artifacts.
type Result struct {
	Slug       string `json:"slug"`
	AppHTML    string `json:"app_html"`
	StudyGuide string `json:"study_guide"`
	Questions  int    `json:"questions"`
}

// Generate writes prep-app/index.html and study-guide.md inside bundleDir.
func Generate(bundleDir string, in Input) (Result, error) {
	if err := os.MkdirAll(filepath.Join(bundleDir, "prep-app"), 0o700); err != nil {
		return Result{}, fmt.Errorf("mkdir prep-app: %w", err)
	}
	genAt := in.GeneratedAt
	if genAt.IsZero() {
		genAt = time.Now().UTC()
	}
	topics := normalizeTopics(in.Skills, in.Assessments)
	questions := buildPracticeQuestions(topics)

	appPath := filepath.Join(bundleDir, "prep-app", "index.html")
	guidePath := filepath.Join(bundleDir, "study-guide.md")

	if err := os.WriteFile(appPath, []byte(renderInteractiveHTML(in, topics, questions, genAt)), 0o600); err != nil {
		return Result{}, fmt.Errorf("write prep-app/index.html: %w", err)
	}
	if err := os.WriteFile(guidePath, []byte(renderStudyGuide(in, topics, questions, genAt)), 0o600); err != nil {
		return Result{}, fmt.Errorf("write study-guide.md: %w", err)
	}
	return Result{
		Slug:       in.Slug,
		AppHTML:    appPath,
		StudyGuide: guidePath,
		Questions:  len(questions),
	}, nil
}

func normalizeTopics(skills, assessments []string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, list := range [][]string{skills, assessments} {
		for _, item := range list {
			clean := strings.TrimSpace(item)
			if clean == "" {
				continue
			}
			k := strings.ToLower(clean)
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = struct{}{}
			out = append(out, clean)
		}
	}
	if len(out) == 0 {
		out = []string{"System Design", "Data Structures & Algorithms", "SQL & Databases"}
	}
	return out
}

func buildPracticeQuestions(topics []string) []Question {
	var qs []Question
	lower := strings.ToLower(strings.Join(topics, " "))
	if strings.Contains(lower, "go") || strings.Contains(lower, "golang") {
		qs = append(qs, Question{
			Topic:       "Go Concurrency",
			Prompt:      "Which pattern prevents goroutine leaks when cancelling a fan-out worker pool?",
			Options:     []string{"Ignore errors and sleep", "Pass context.Context and wait with sync.WaitGroup", "Use unbuffered global channels", "Spawn detached infinite loops"},
			AnswerIndex: 1,
			Explanation: "Propagating context cancellation and waiting for worker completion ensures all goroutines exit cleanly.",
		})
	}
	if strings.Contains(lower, "postgres") || strings.Contains(lower, "sql") || strings.Contains(lower, "database") {
		qs = append(qs, Question{
			Topic:       "PostgreSQL",
			Prompt:      "What is the most effective way to prevent deadlocks during multi-row UPDATE transactions?",
			Options:     []string{"Increase max_connections", "Lock rows in a consistent deterministic key order", "Disable transactions", "Retry without backoff forever"},
			AnswerIndex: 1,
			Explanation: "Acquiring row locks in sorted primary-key order eliminates circular wait cycles that cause 40P01 deadlocks.",
		})
	}
	if strings.Contains(lower, "rust") {
		qs = append(qs, Question{
			Topic:       "Rust Ownership",
			Prompt:      "Which borrowing rule guarantees data-race freedom at compile time?",
			Options:     []string{"Any number of mutable references", "Either one mutable reference or any number of immutable references", "Raw pointers everywhere", "Global mutable statics"},
			AnswerIndex: 1,
			Explanation: "Rust enforces aliasing XOR mutability at compile time, preventing unsynchronized concurrent writes.",
		})
	}
	qs = append(qs,
		Question{
			Topic:       "System Design",
			Prompt:      "When designing an idempotent write endpoint, what prevents duplicate side effects on client retry?",
			Options:     []string{"Disabling HTTP timeouts", "Client-supplied idempotency key stored under a unique constraint", "Random sleep delays", "Logging warnings only"},
			AnswerIndex: 1,
			Explanation: "Persisting the idempotency key uniquely in the database ensures retried requests return the original outcome.",
		},
		Question{
			Topic:       "Algorithms",
			Prompt:      "Which data structure gives O(1) average lookup and preserves LRU eviction order in O(1)?",
			Options:     []string{"Binary heap", "Hash map + doubly linked list", "Sorted slice", "Trie"},
			AnswerIndex: 1,
			Explanation: "The map indexes nodes in O(1) while the doubly linked list supports O(1) move-to-front and tail eviction.",
		},
		Question{
			Topic:       "Debugging & Production",
			Prompt:      "You observe sudden p99 latency spikes with flat CPU usage. Which hypothesis should you check first?",
			Options:     []string{"Lock contention, slow downstream I/O, or connection pool exhaustion", "Compiler version mismatch", "Monitor brightness", "Git branch naming"},
			AnswerIndex: 0,
			Explanation: "Flat CPU with rising tail latency usually indicates threads/goroutines waiting on locks, pools, or external I/O.",
		},
	)
	return qs
}

func renderStudyGuide(in Input, topics []string, qs []Question, genAt time.Time) string {
	var sb strings.Builder
	title := strings.TrimSpace(in.Company + " — " + in.Role)
	if strings.Trim(title, " —") == "" {
		title = in.Slug
	}
	fmt.Fprintf(&sb, "# Practice Study Guide: %s\n\n", title)
	fmt.Fprintf(&sb, "_Generated %s (strictly offline practice-only material — never for live interviews)._\n\n", genAt.Format("2006-01-02"))
	sb.WriteString("## Focus Topics\n")
	for _, t := range topics {
		fmt.Fprintf(&sb, "- %s\n", t)
	}
	sb.WriteString("\n## Suggested 60-Minute Drill\n")
	sb.WriteString("1. **10 min:** Review topic concepts and sketch trade-offs on paper.\n")
	sb.WriteString("2. **25 min:** Open `prep-app/index.html` and complete the interactive practice quiz.\n")
	sb.WriteString("3. **25 min:** Implement one small timed coding exercise with unit tests and edge-case checks.\n\n")
	sb.WriteString("## Practice Questions Summary\n")
	for i, q := range qs {
		fmt.Fprintf(&sb, "%d. **[%s]** %s\n", i+1, q.Topic, q.Prompt)
	}
	return sb.String()
}

func renderInteractiveHTML(in Input, topics []string, qs []Question, genAt time.Time) string {
	qJSON, err := json.Marshal(qs)
	if err != nil {
		qJSON = []byte("[]")
	}
	title := strings.TrimSpace(in.Company + " - " + in.Role)
	if strings.Trim(title, " -") == "" {
		title = in.Slug
	}
	safeTitle := html.EscapeString(title)
	safeTopics := html.EscapeString(strings.Join(topics, ", "))
	return fmt.Sprintf(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Practice Prep — %s</title>
<style>
  body { font-family: system-ui, -apple-system, sans-serif; max-width: 760px; margin: 2rem auto; padding: 0 1rem; color: #1f2937; background: #f9fafb; }
  .card { background: #fff; border: 1px solid #e5e7eb; border-radius: 10px; padding: 1.25rem; margin: 1rem 0; box-shadow: 0 1px 2px rgba(0,0,0,.04); }
  .meta { color: #6b7280; font-size: 0.9rem; }
  button.opt { display: block; width: 100%%; text-align: left; margin: 0.45rem 0; padding: 0.65rem 0.9rem; border: 1px solid #d1d5db; border-radius: 6px; background: #fff; cursor: pointer; font-size: 0.95rem; }
  button.opt:hover { background: #f3f4f6; }
  button.opt.correct { background: #dcfce7; border-color: #16a34a; }
  button.opt.wrong { background: #fee2e2; border-color: #dc2626; }
  .bar { height: 8px; background: #e5e7eb; border-radius: 999px; overflow: hidden; margin-top: 0.5rem; }
  .bar > div { height: 100%%; width: 0%%; background: #2563eb; transition: width .2s; }
  .exp { margin-top: 0.6rem; font-size: 0.92rem; color: #374151; }
  .note { background: #eff6ff; border-left: 4px solid #2563eb; padding: 0.7rem 0.9rem; font-size: 0.9rem; }
</style>
</head>
<body>
  <h1>Assessment Practice: %s</h1>
  <p class="meta">Focus: %s · Generated %s</p>
  <p class="note">Offline practice-only study app (zero external requests). Use strictly before an assessment.</p>
  <div class="card">
    <div id="score">Score: 0 / %d</div>
    <div class="bar"><div id="prog"></div></div>
  </div>
  <div id="quiz"></div>
<script>
const questions = %s;
let answered = new Set();
let correctCount = 0;
const root = document.getElementById('quiz');
questions.forEach((q, qi) => {
  const card = document.createElement('div');
  card.className = 'card';
  const hdr = document.createElement('div');
  hdr.className = 'meta';
  hdr.textContent = (qi + 1) + '. ' + q.topic;
  const p = document.createElement('h3');
  p.textContent = q.prompt;
  const exp = document.createElement('div');
  exp.className = 'exp';
  card.appendChild(hdr);
  card.appendChild(p);
  q.options.forEach((opt, oi) => {
    const btn = document.createElement('button');
    btn.className = 'opt';
    btn.textContent = opt;
    btn.onclick = () => {
      if (answered.has(qi)) return;
      answered.add(qi);
      if (oi === q.answer_index) { btn.classList.add('correct'); correctCount++; }
      else { btn.classList.add('wrong'); }
      exp.textContent = q.explanation;
      document.getElementById('score').textContent = 'Score: ' + correctCount + ' / ' + questions.length;
      document.getElementById('prog').style.width = ((answered.size / questions.length) * 100) + '%%';
    };
    card.appendChild(btn);
  });
  card.appendChild(exp);
  root.appendChild(card);
});
</script>
</body>
</html>
`, safeTitle, safeTitle, safeTopics, genAt.Format("2006-01-02"), len(qs), string(qJSON))
}
