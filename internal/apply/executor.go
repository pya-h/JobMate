// Package apply enforces apply-mode policy gates, caps, cooldowns,
// duplicate protection, transactional submission, handoff.json generation,
// and atomic pending/applied/archive folder transitions.
package apply

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/browser/cdp"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/form"
	"github.com/pya-h/JobMate/internal/workspace"
)

// HandoffFiles enumerates bundle deliverables referenced by handoff.json.
type HandoffFiles struct {
	ResumePDF      string  `json:"resume_pdf"`
	CoverLetterPDF *string `json:"cover_letter_pdf"`
	AnswersMD      string  `json:"answers_md"`
	NotesMD        string  `json:"notes_md"`
}

// PrefillField provides selector + value data for manual or companion prefill.
type PrefillField struct {
	Selector string `json:"selector"`
	Label    string `json:"label"`
	Value    string `json:"value"`
}

// HandoffPayload is written to handoff.json on every non-submitted outcome.
type HandoffPayload struct {
	Slug           string             `json:"slug"`
	JobID          string             `json:"job_id,omitempty"`
	Title          string             `json:"title,omitempty"`
	Company        string             `json:"company,omitempty"`
	ApplyURL       string             `json:"apply_url"`
	CompanyURL     string             `json:"company_url,omitempty"`
	Status         string             `json:"status"`
	Blocker        domain.BlockerCode `json:"blocker"`
	BlockerDetail  string             `json:"blocker_detail"`
	ATSScore       int                `json:"ats_score,omitempty"`
	QAPassed       *bool              `json:"qa_passed,omitempty"`
	RequiredSkills []string           `json:"required_skills,omitempty"`
	Files          HandoffFiles       `json:"files"`
	PrefillFields  []PrefillField     `json:"prefill_fields,omitempty"`
}

// Policy configures execution guards.
type Policy struct {
	ApplyMode              domain.ApplyMode
	DailyApplyCap          int
	PerCompanyCooldownDays int
	AppliedToday           int
	AlreadyAppliedJob      bool
	CompanyLastAppliedAt   *time.Time
}

// Request bundles inputs for a single transactional apply attempt.
type Request struct {
	Workspace      workspace.Paths
	Slug           string
	JobID          string
	Title          string
	Company        string
	CompanyURL     string
	ApplyURL       string
	Capture        form.CaptureResult
	Policy         Policy
	QAClean        bool
	QADetail       string
	ATSScore       int
	RequiredSkills []string
	UserApproved   bool
	UserDeclined   bool
	Submitter      cdp.FormSubmitter
	ResumePDFPath  string
	CoverPDFPath   string
	Now            func() time.Time
}

// Outcome records the final state after executing policy and optional submit.
type Outcome struct {
	Slug          string                    `json:"slug"`
	State         domain.ApplicationState   `json:"state"`
	Blocker       domain.BlockerCode        `json:"blocker,omitempty"`
	BlockerDetail string                    `json:"blocker_detail,omitempty"`
	BundleDir     string                    `json:"bundle_dir"`
	ReceiptPath   string                    `json:"receipt_path,omitempty"`
	HandoffPath   string                    `json:"handoff_path,omitempty"`
	Submitted     bool                      `json:"submitted"`
	AwaitApproval bool                      `json:"await_approval"`
	Channel       domain.ApplicationChannel `json:"channel"`
}

// CheckPreconditions returns the first policy or form blocker preventing auto-submit.
func CheckPreconditions(req Request, now time.Time) (domain.BlockerCode, string, bool) {
	if req.Policy.AlreadyAppliedJob {
		return domain.BlockerDailyCapReached, "duplicate application: job already applied", false
	}
	if req.Policy.PerCompanyCooldownDays > 0 && req.Policy.CompanyLastAppliedAt != nil {
		cutoff := now.Add(-time.Duration(req.Policy.PerCompanyCooldownDays) * 24 * time.Hour)
		if req.Policy.CompanyLastAppliedAt.After(cutoff) {
			return domain.BlockerDailyCapReached, fmt.Sprintf("company cooldown active (%d days)", req.Policy.PerCompanyCooldownDays), false
		}
	}
	if req.Policy.DailyApplyCap > 0 && req.Policy.AppliedToday >= req.Policy.DailyApplyCap {
		return domain.BlockerDailyCapReached, fmt.Sprintf("daily apply cap reached (%d/%d)", req.Policy.AppliedToday, req.Policy.DailyApplyCap), false
	}
	if !req.QAClean {
		detail := req.QADetail
		if detail == "" {
			detail = "QA or Humanizer checks failed"
		}
		return domain.BlockerMissingRequiredFact, detail, false
	}
	if req.Capture.HasAntiBotGate {
		return domain.BlockerAntiBot, req.Capture.AntiBotDetail, false
	}
	if req.Capture.HasAuthGate {
		return domain.BlockerAuthRequired, req.Capture.AuthDetail, false
	}
	if req.Capture.HasEmailCodeGate {
		return domain.BlockerEmailVerification, req.Capture.EmailCodeDetail, false
	}
	if req.Capture.Schema.HasOwnWordsClause {
		return domain.BlockerOwnWordsRequired, req.Capture.Schema.OwnWordsExcerpt, false
	}
	if req.Capture.Schema.CountryDropdownHasUsr != nil && !*req.Capture.Schema.CountryDropdownHasUsr {
		return domain.BlockerCountryExcluded, req.Capture.PrimaryBlockerNotes, false
	}
	if req.Capture.Schema.Capturability != domain.CapturabilityFull {
		return domain.BlockerSPA, fmt.Sprintf("capturability is %s", req.Capture.Schema.Capturability), false
	}
	for _, f := range req.Capture.Schema.Fields {
		if f.Required && f.InputType != "checkbox" && strings.TrimSpace(f.SuggestedValue) == "" {
			if f.InputType == "file" && f.MappedKBKey == "resume_file" && req.ResumePDFPath != "" {
				continue
			}
			if f.InputType == "file" && f.MappedKBKey == "cover_letter_file" && req.CoverPDFPath != "" {
				continue
			}
			return domain.BlockerMissingRequiredFact, fmt.Sprintf("missing required answer for %q", f.Label), false
		}
	}

	switch req.Policy.ApplyMode {
	case "", domain.ApplyModePrepareOnly:
		return domain.BlockerPrepareOnly, "apply_mode is prepare_only", false
	case domain.ApplyModeConfirmEach:
		if req.UserDeclined {
			return domain.BlockerUserDeclined, "user declined submission", false
		}
		if !req.UserApproved {
			return domain.BlockerNone, "awaiting explicit user approval", true
		}
		return domain.BlockerNone, "", false
	case domain.ApplyModeFullAuto:
		return domain.BlockerNone, "", false
	default:
		return domain.BlockerPrepareOnly, "unknown apply_mode defaulted to prepare_only", false
	}
}

// Execute enforces preconditions, submits when permitted, writes handoff.json
// on any blocker, and performs atomic pending->applied transitions on success.
func Execute(ctx context.Context, req Request) (Outcome, error) {
	nowFn := req.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()

	pendingDir, err := workspace.Confine(req.Workspace.PendingDir, req.Slug)
	if err != nil {
		return Outcome{}, fmt.Errorf("confine pending dir: %w", err)
	}
	if err := os.MkdirAll(pendingDir, 0o700); err != nil {
		return Outcome{}, fmt.Errorf("mkdir pending bundle: %w", err)
	}

	blocker, detail, awaitApproval := CheckPreconditions(req, now)
	prefill := buildPrefillFields(req.Capture.Schema.Fields, req.ResumePDFPath, req.CoverPDFPath)
	if awaitApproval {
		handoffPath, hErr := WriteHandoff(pendingDir, makeHandoff(pendingDir, req, "AWAITING_APPROVAL", domain.BlockerNone, detail, prefill))
		if hErr != nil {
			return Outcome{}, hErr
		}
		return Outcome{
			Slug:          req.Slug,
			State:         domain.StateAwaitingApproval,
			BlockerDetail: detail,
			BundleDir:     pendingDir,
			HandoffPath:   handoffPath,
			AwaitApproval: true,
			Channel:       domain.ChannelConfirmEach,
		}, nil
	}
	if blocker != domain.BlockerNone {
		handoffPath, hErr := WriteHandoff(pendingDir, makeHandoff(pendingDir, req, "MANUAL_HANDOFF", blocker, detail, prefill))
		if hErr != nil {
			return Outcome{}, hErr
		}
		return Outcome{
			Slug:          req.Slug,
			State:         domain.StateManualHandoff,
			Blocker:       blocker,
			BlockerDetail: detail,
			BundleDir:     pendingDir,
			HandoffPath:   handoffPath,
			Channel:       domain.ChannelManual,
		}, nil
	}

	if req.Submitter == nil {
		handoffPath, hErr := WriteHandoff(pendingDir, makeHandoff(pendingDir, req, "MANUAL_HANDOFF", domain.BlockerSPA, "no browser submitter available", prefill))
		if hErr != nil {
			return Outcome{}, hErr
		}
		return Outcome{
			Slug:          req.Slug,
			State:         domain.StateManualHandoff,
			Blocker:       domain.BlockerSPA,
			BlockerDetail: "no browser submitter available",
			BundleDir:     pendingDir,
			HandoffPath:   handoffPath,
			Channel:       domain.ChannelManual,
		}, nil
	}

	submitFields := buildSubmitFields(req.Capture.Schema.Fields, req.ResumePDFPath, req.CoverPDFPath)
	subRes, subErr := req.Submitter.SubmitForm(ctx, req.ApplyURL, submitFields)
	if subErr != nil {
		handoffPath, hErr := WriteHandoff(pendingDir, makeHandoff(pendingDir, req, "MANUAL_HANDOFF", domain.BlockerSPA, subErr.Error(), prefill))
		if hErr != nil {
			return Outcome{}, hErr
		}
		return Outcome{
			Slug:          req.Slug,
			State:         domain.StateManualHandoff,
			Blocker:       domain.BlockerSPA,
			BlockerDetail: subErr.Error(),
			BundleDir:     pendingDir,
			HandoffPath:   handoffPath,
			Channel:       domain.ChannelManual,
		}, nil
	}

	receiptPath := ""
	if len(subRes.ReceiptPNG) > 0 {
		rp := filepath.Join(pendingDir, "submission-receipt.png")
		if wErr := os.WriteFile(rp, subRes.ReceiptPNG, 0o600); wErr == nil {
			receiptPath = rp
		}
	}

	if subRes.EmailCodeRequired {
		handoffPath, hErr := WriteHandoff(pendingDir, makeHandoff(pendingDir, req, "MANUAL_HANDOFF", domain.BlockerEmailVerification, subRes.ConfirmationMessage, prefill))
		if hErr != nil {
			return Outcome{}, hErr
		}
		return Outcome{
			Slug:          req.Slug,
			State:         domain.StateManualHandoff,
			Blocker:       domain.BlockerEmailVerification,
			BlockerDetail: subRes.ConfirmationMessage,
			BundleDir:     pendingDir,
			ReceiptPath:   receiptPath,
			HandoffPath:   handoffPath,
			Channel:       domain.ChannelManual,
		}, nil
	}

	if !subRes.Submitted {
		reason := subRes.AssertionError
		if reason == "" {
			reason = "submission was not confirmed"
		}
		handoffPath, hErr := WriteHandoff(pendingDir, makeHandoff(pendingDir, req, "MANUAL_HANDOFF", domain.BlockerSPA, reason, prefill))
		if hErr != nil {
			return Outcome{}, hErr
		}
		return Outcome{
			Slug:          req.Slug,
			State:         domain.StateManualHandoff,
			Blocker:       domain.BlockerSPA,
			BlockerDetail: reason,
			BundleDir:     pendingDir,
			ReceiptPath:   receiptPath,
			HandoffPath:   handoffPath,
			Channel:       domain.ChannelManual,
		}, nil
	}

	// Remove stale handoff file if present after successful approval->submit.
	if err := os.Remove(filepath.Join(pendingDir, "handoff.json")); err != nil && !os.IsNotExist(err) {
		return Outcome{}, fmt.Errorf("remove stale handoff: %w", err)
	}
	appliedDir, err := TransitionFolder(req.Workspace, req.Slug, req.Workspace.AppliedDir)
	if err != nil {
		return Outcome{}, fmt.Errorf("transition to applied: %w", err)
	}
	if receiptPath != "" {
		receiptPath = filepath.Join(appliedDir, "submission-receipt.png")
	}
	ch := domain.ChannelFullAuto
	if req.Policy.ApplyMode == domain.ApplyModeConfirmEach {
		ch = domain.ChannelConfirmEach
	}
	return Outcome{
		Slug:        req.Slug,
		State:       domain.StateApplied,
		BundleDir:   appliedDir,
		ReceiptPath: receiptPath,
		Submitted:   true,
		Channel:     ch,
	}, nil
}

// WriteHandoff persists handoff.json atomically inside bundleDir.
func WriteHandoff(bundleDir string, payload HandoffPayload) (string, error) {
	if err := os.MkdirAll(bundleDir, 0o700); err != nil {
		return "", fmt.Errorf("mkdir handoff dir: %w", err)
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal handoff: %w", err)
	}
	path := filepath.Join(bundleDir, "handoff.json")
	tmp, err := os.CreateTemp(bundleDir, ".handoff-*")
	if err != nil {
		return "", fmt.Errorf("create temp handoff: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		if rErr := os.Remove(tmpName); rErr != nil && !os.IsNotExist(rErr) {
			return
		}
	}
	if _, err := tmp.Write(raw); err != nil {
		if cErr := tmp.Close(); cErr != nil {
			cleanup()
			return "", fmt.Errorf("write temp handoff: %w", err)
		}
		cleanup()
		return "", fmt.Errorf("write temp handoff: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		if cErr := tmp.Close(); cErr != nil {
			cleanup()
			return "", fmt.Errorf("sync temp handoff: %w", err)
		}
		cleanup()
		return "", fmt.Errorf("sync temp handoff: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return "", fmt.Errorf("close temp handoff: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return "", fmt.Errorf("rename temp handoff: %w", err)
	}
	return path, nil
}

// TransitionFolder atomically moves a bundle directory into targetRoot/<slug>/.
func TransitionFolder(ws workspace.Paths, slug, targetRoot string) (string, error) {
	dst, err := workspace.Confine(targetRoot, slug)
	if err != nil {
		return "", fmt.Errorf("confine target folder: %w", err)
	}
	if err := os.MkdirAll(targetRoot, 0o700); err != nil {
		return "", fmt.Errorf("mkdir target root: %w", err)
	}
	src := ""
	for _, root := range []string{ws.PendingDir, ws.AppliedDir, ws.ArchiveDir} {
		cand, cErr := workspace.Confine(root, slug)
		if cErr != nil {
			continue
		}
		if info, sErr := os.Stat(cand); sErr == nil && info.IsDir() {
			src = cand
			break
		}
	}
	if src == "" {
		return "", domain.NewError(domain.ErrKindNotFound, "apply.TransitionFolder", fmt.Sprintf("bundle folder %q not found", slug), domain.ErrNotFound)
	}
	if filepath.Clean(src) == filepath.Clean(dst) {
		return dst, nil
	}
	if info, sErr := os.Stat(dst); sErr == nil && info.IsDir() {
		entries, rErr := os.ReadDir(dst)
		if rErr == nil && len(entries) > 0 {
			return "", domain.NewError(domain.ErrKindConflict, "apply.TransitionFolder", fmt.Sprintf("destination bundle %q already exists and is non-empty", dst), domain.ErrConflict)
		}
	}
	if err := os.Rename(src, dst); err != nil {
		return "", fmt.Errorf("atomic move %s -> %s: %w", src, dst, err)
	}
	return dst, nil
}

func makeHandoff(bundleDir string, req Request, status string, blocker domain.BlockerCode, detail string, prefill []PrefillField) HandoffPayload {
	var existing HandoffPayload
	if raw, err := os.ReadFile(filepath.Join(bundleDir, "handoff.json")); err == nil {
		if uErr := json.Unmarshal(raw, &existing); uErr != nil {
			existing = HandoffPayload{}
		}
	}
	var cl *string
	if req.CoverPDFPath != "" {
		name := filepath.Base(req.CoverPDFPath)
		cl = &name
	}
	resumeName := "resume.pdf"
	if req.ResumePDFPath != "" {
		resumeName = filepath.Base(req.ResumePDFPath)
	}
	hp := HandoffPayload{
		Slug:           req.Slug,
		JobID:          firstNonEmpty(req.JobID, existing.JobID),
		Title:          firstNonEmpty(req.Title, existing.Title),
		Company:        firstNonEmpty(req.Company, existing.Company),
		ApplyURL:       firstNonEmpty(req.ApplyURL, existing.ApplyURL),
		CompanyURL:     firstNonEmpty(req.CompanyURL, existing.CompanyURL),
		Status:         status,
		Blocker:        blocker,
		BlockerDetail:  detail,
		ATSScore:       req.ATSScore,
		QAPassed:       existing.QAPassed,
		RequiredSkills: req.RequiredSkills,
		Files: HandoffFiles{
			ResumePDF:      resumeName,
			CoverLetterPDF: cl,
			AnswersMD:      "application-answers.md",
			NotesMD:        "notes.md",
		},
		PrefillFields: prefill,
	}
	if hp.ATSScore == 0 {
		hp.ATSScore = existing.ATSScore
	}
	if len(hp.RequiredSkills) == 0 {
		hp.RequiredSkills = existing.RequiredSkills
	}
	qa := req.QAClean
	hp.QAPassed = &qa
	return hp
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func safeFieldSelector(f domain.FormField) string {
	if f.ID != "" && !strings.HasPrefix(f.ID, "f_") && !strings.HasPrefix(f.ID, "gh_") {
		if isSimpleCSSID(f.ID) {
			return "#" + f.ID
		}
		return fmt.Sprintf(`[id="%s"]`, strings.ReplaceAll(f.ID, `"`, `\"`))
	}
	if f.Name != "" {
		return fmt.Sprintf(`[name="%s"]`, strings.ReplaceAll(f.Name, `"`, `\"`))
	}
	return ""
}

func isSimpleCSSID(id string) bool {
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_'
		if !ok {
			return false
		}
	}
	return len(id) > 0
}

func buildPrefillFields(fields []domain.FormField, resumePath, coverPath string) []PrefillField {
	out := make([]PrefillField, 0, len(fields))
	for _, f := range fields {
		if f.Classification == domain.FieldConsentGate && (f.MappedKBKey == "own_words_attestation" || f.RequiresUserRewrite) {
			continue
		}
		val := f.SuggestedValue
		if f.InputType == "file" {
			if f.MappedKBKey == "cover_letter_file" && coverPath != "" {
				val = coverPath
			} else if f.MappedKBKey == "resume_file" && resumePath != "" {
				val = resumePath
			}
		}
		if val == "" {
			continue
		}
		out = append(out, PrefillField{
			Selector: safeFieldSelector(f),
			Label:    f.Label,
			Value:    val,
		})
	}
	return out
}

func buildSubmitFields(fields []domain.FormField, resumePath, coverPath string) []cdp.SubmitField {
	out := make([]cdp.SubmitField, 0, len(fields))
	for _, f := range fields {
		val := f.SuggestedValue
		if f.Classification == domain.FieldConsentGate && (f.MappedKBKey == "own_words_attestation" || f.RequiresUserRewrite) {
			val = "false"
		}
		if f.InputType == "file" {
			if f.MappedKBKey == "cover_letter_file" && coverPath != "" {
				val = coverPath
			} else if f.MappedKBKey == "resume_file" && resumePath != "" {
				val = resumePath
			}
		}
		out = append(out, cdp.SubmitField{
			Selector:  safeFieldSelector(f),
			Name:      f.Name,
			Label:     f.Label,
			InputType: f.InputType,
			Required:  f.Required,
			Value:     val,
		})
	}
	return out
}
