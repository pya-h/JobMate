package kb

import (
	"fmt"
	"os"
	"strings"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/workspace"
)

// ProfileFile is the KB artifact that holds human-editable identity metadata.
const ProfileFile = "profile.md"

type profileKey struct {
	key     string // normalized lowercase key matched against parsed lines
	display string // canonical display form used when appending missing keys
}

var profileIdentityKeys = []profileKey{
	{"full name", "Full Name"},
	{"email", "Email"},
	{"phone", "Phone"},
	{"residence country", "Residence Country"},
	{"citizenship", "Citizenship"},
	{"timezone", "Timezone"},
	{"work authorization", "Work Authorization"},
	{"relocation", "Relocation"},
	{"notice period", "Notice Period"},
	{"languages", "Languages"},
}

var profileLinkKeys = []profileKey{
	{"github", "GitHub"},
	{"linkedin", "LinkedIn"},
	{"portfolio", "Portfolio"},
	{"website", "Website"},
	{"x", "X"},
}

// starterIdentityValues are the default identity values the starter profile.md
// ships with (see starterTemplates in manage.go). Keys match the normalized
// profileIdentityKeys entries.
var starterIdentityValues = map[string]string{
	"full name":     "Your Name",
	"email":         "you@example.com",
	"timezone":      "UTC+00:00",
	"relocation":    "Open to remote",
	"notice period": "2 weeks",
}

// IsStarterIdentityValue reports whether value is still the untouched starter
// placeholder for the given canonical profile key (e.g. "full name", "email").
// Matching is case-insensitive; unknown keys and empty values return false.
// KB collection uses this to treat placeholders as unset so real data can
// replace them, while values the user actually wrote are preserved.
func IsStarterIdentityValue(key, value string) bool {
	normKey := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(key)), "_", " ")
	placeholder, ok := starterIdentityValues[normKey]
	if !ok {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(value), placeholder)
}

// SyncProfileIdentity rewrites the ## Identity and ## Links sections of
// profile.md so they reflect the compiled KB identity. Compiled values that
// are empty never overwrite text the user already wrote; known keys missing
// from a section are appended only when a compiled value exists for them.
// Sections that are absent are left untouched, and the file is only rewritten
// when the rendered result differs. Returns true when profile.md changed.
func SyncProfileIdentity(kbDir string, id domain.Identity) (bool, error) {
	path, err := workspace.Confine(kbDir, ProfileFile)
	if err != nil {
		return false, fmt.Errorf("confine profile: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("read profile: %w", err)
	}
	original := string(data)
	updated := syncProfileSection(original, "identity", profileIdentityKeys, profileIdentityUpdates(id))
	updated = syncProfileSection(updated, "links", profileLinkKeys, profileLinkUpdates(id.Links))
	if updated == original {
		return false, nil
	}
	if err := writeFileAtomic(path, []byte(updated)); err != nil {
		return false, err
	}
	return true, nil
}

func profileIdentityUpdates(id domain.Identity) map[string]string {
	updates := make(map[string]string, len(profileIdentityKeys))
	setIfNonEmpty := func(key, val string) {
		if v := strings.TrimSpace(val); v != "" {
			updates[key] = v
		}
	}
	setIfNonEmpty("full name", id.FullName)
	setIfNonEmpty("email", id.Email)
	setIfNonEmpty("phone", id.Phone)
	setIfNonEmpty("residence country", id.ResidenceCountry)
	setIfNonEmpty("citizenship", formatProfileList(id.CitizenshipCountries))
	setIfNonEmpty("timezone", id.Timezone)
	setIfNonEmpty("work authorization", formatProfileList(id.WorkAuthorizationFacts))
	setIfNonEmpty("relocation", id.RelocationWillingness)
	setIfNonEmpty("notice period", id.NoticePeriod)
	setIfNonEmpty("languages", formatProfileLanguages(id.Languages))
	return updates
}

func profileLinkUpdates(links domain.IdentityLinks) map[string]string {
	updates := make(map[string]string, len(profileLinkKeys))
	setIfNonEmpty := func(key, val string) {
		if v := strings.TrimSpace(val); v != "" {
			updates[key] = v
		}
	}
	ghAll := make([]string, 0, 1+len(links.GitHubs))
	ghAll = appendUniqueFold(ghAll, []string{links.GitHub})
	ghAll = appendUniqueFold(ghAll, links.GitHubs)
	if len(ghAll) > 0 {
		updates["github"] = strings.Join(ghAll, ", ")
	}
	setIfNonEmpty("linkedin", links.LinkedIn)
	setIfNonEmpty("portfolio", links.Portfolio)
	setIfNonEmpty("website", links.Website)
	setIfNonEmpty("x", links.X)
	return updates
}

func formatProfileList(items []string) string {
	hasDelim := false
	clean := make([]string, 0, len(items))
	for _, it := range items {
		t := strings.TrimSpace(it)
		if t == "" {
			continue
		}
		if strings.ContainsAny(t, ",;") {
			hasDelim = true
		}
		clean = append(clean, t)
	}
	if len(clean) == 0 {
		return ""
	}
	if hasDelim {
		return joinListField(clean)
	}
	return strings.Join(clean, ", ")
}

func formatProfileLanguages(langs []domain.LanguageSkill) string {
	parts := make([]string, 0, len(langs))
	for _, l := range langs {
		name := strings.TrimSpace(l.Name)
		if name == "" {
			continue
		}
		if level := strings.TrimSpace(l.Level); level != "" && !strings.EqualFold(level, "unspecified") {
			name += " (" + level + ")"
		}
		parts = append(parts, name)
	}
	return strings.Join(parts, ", ")
}

// syncProfileSection rewrites the "## <heading>" block of content according to
// updates (normalized key -> new value). Existing field lines keep their prefix
// style and unknown keys are preserved verbatim; canonical keys that are
// missing from the section are appended in template order when an update
// exists for them. Content outside the section is never touched.
func syncProfileSection(content, heading string, keys []profileKey, updates map[string]string) string {
	if len(updates) == 0 {
		return content
	}
	lines := strings.Split(content, "\n")
	target := "## " + heading
	start := -1
	for i, line := range lines {
		if strings.EqualFold(strings.TrimSpace(line), target) {
			start = i
			break
		}
	}
	if start < 0 {
		return content
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if strings.HasPrefix(t, "## ") || strings.HasPrefix(t, "# ") {
			end = i
			break
		}
	}

	seen := make(map[string]bool, len(keys))
	section := make([]string, 0, end-start)
	for i := start + 1; i < end; i++ {
		prefix, key, value, isField := splitProfileFieldLine(strings.TrimSpace(lines[i]))
		if !isField {
			section = append(section, lines[i])
			continue
		}
		canonKey := canonicalProfileKey(key)
		seen[canonKey] = true
		newVal, ok := updates[canonKey]
		if !ok || strings.TrimSpace(value) == newVal {
			section = append(section, lines[i])
			continue
		}
		// Replace only the value, preserving the user's key text and prefix style.
		section = append(section, prefix+key+": "+newVal)
	}

	var missing []profileKey
	for _, k := range keys {
		if !seen[k.key] && updates[k.key] != "" {
			missing = append(missing, k)
		}
	}
	// Insert new keys before trailing blank lines so spacing stays natural.
	// The tail is copied first: appending onto a slice of section would
	// otherwise overwrite section's own backing array when capacity allows.
	if len(missing) > 0 {
		trail := 0
		for trail < len(section) && strings.TrimSpace(section[len(section)-1-trail]) == "" {
			trail++
		}
		head := section[:len(section)-trail]
		tail := append([]string(nil), section[len(section)-trail:]...)
		section = make([]string, 0, len(head)+len(missing)+len(tail))
		section = append(section, head...)
		for _, k := range missing {
			section = append(section, k.display+": "+updates[k.key])
		}
		section = append(section, tail...)
	}

	out := append([]string{}, lines[:start+1]...)
	out = append(out, section...)
	out = append(out, lines[end:]...)
	return strings.Join(out, "\n")
}

func canonicalProfileKey(raw string) string {
	k := strings.ToLower(strings.TrimSpace(strings.Trim(raw, "*_`")))
	switch k {
	case "name":
		return "full name"
	case "e-mail":
		return "email"
	case "mobile", "tel", "telephone":
		return "phone"
	case "country", "location", "residence", "current location", "based in", "city":
		return "residence country"
	case "nationality":
		return "citizenship"
	case "time zone":
		return "timezone"
	case "work auth", "visa", "work permit":
		return "work authorization"
	case "relocation willingness":
		return "relocation"
	case "notice", "availability", "start date":
		return "notice period"
	case "twitter":
		return "x"
	default:
		return k
	}
}

// splitProfileFieldLine recognizes "Key: value" lines with an optional "- " or
// "* " bullet prefix. It returns the prefix, the key text as written, the value
// text, and whether the line is a field line at all.
func splitProfileFieldLine(trimmed string) (prefix, key, value string, ok bool) {
	rest := trimmed
	switch {
	case strings.HasPrefix(rest, "- "):
		prefix, rest = "- ", strings.TrimSpace(rest[2:])
	case strings.HasPrefix(rest, "* "):
		prefix, rest = "* ", strings.TrimSpace(rest[2:])
	}
	k, v, found := strings.Cut(rest, ":")
	if !found {
		return "", "", "", false
	}
	key = strings.TrimSpace(strings.Trim(k, "*_`"))
	if key == "" {
		return "", "", "", false
	}
	return prefix, key, strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(v), "*_")), true
}
