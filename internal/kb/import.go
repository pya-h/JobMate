package kb

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pya-h/JobMate/internal/workspace"
)

type ImportResult struct {
	Converted []string `json:"converted"`
	Skipped   []string `json:"skipped,omitempty"`
}

// ImportFromDir converts LinkedIn export CSVs and JSON Resume files in
// kb/imports/ into Markdown documents inside kb/, leaving kb/imports/ ignored
// by KB compilation.
func ImportFromDir(importsDir, kbDir string) (ImportResult, error) {
	var res ImportResult
	entries, err := os.ReadDir(importsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return res, nil
		}
		return res, fmt.Errorf("read imports dir: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		src := filepath.Join(importsDir, entry.Name())
		lower := strings.ToLower(entry.Name())
		var outName, content string
		var convErr error

		switch lower {
		case "positions.csv":
			outName = "linkedin-experience.md"
			content, convErr = convertPositionsCSV(src)
		case "skills.csv":
			outName = "linkedin-skills.md"
			content, convErr = convertSkillsCSV(src)
		case "education.csv":
			outName = "linkedin-education.md"
			content, convErr = convertEducationCSV(src)
		case "connections.csv":
			outName = "linkedin-connections.md"
			content, convErr = convertConnectionsCSV(src)
		default:
			if strings.HasSuffix(lower, ".json") {
				outName = strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name())) + ".md"
				content, convErr = convertJSONResume(src)
			} else {
				res.Skipped = append(res.Skipped, entry.Name())
				continue
			}
		}
		if convErr != nil {
			return res, fmt.Errorf("import %s: %w", entry.Name(), convErr)
		}
		dst, err := workspace.Confine(kbDir, outName)
		if err != nil {
			return res, fmt.Errorf("confine import output %s: %w", outName, err)
		}
		if err := os.WriteFile(dst, []byte(content), 0o600); err != nil {
			return res, fmt.Errorf("write %s: %w", outName, err)
		}
		res.Converted = append(res.Converted, outName)
	}
	return res, nil
}

func readCSVRecords(path string) (header []string, rows [][]string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, fmt.Errorf("open csv: %w", err)
	}
	defer func() {
		if cErr := f.Close(); cErr != nil && err == nil {
			err = fmt.Errorf("close csv: %w", cErr)
		}
	}()
	r := csv.NewReader(f)
	r.FieldsPerRecord = -1
	all, err := r.ReadAll()
	if err != nil {
		return nil, nil, fmt.Errorf("read csv: %w", err)
	}
	if len(all) == 0 {
		return nil, nil, nil
	}
	return all[0], all[1:], nil
}

func colIndex(header []string) map[string]int {
	idx := make(map[string]int, len(header))
	for i, h := range header {
		idx[strings.ToLower(strings.TrimSpace(h))] = i
	}
	return idx
}

func cell(row []string, idx map[string]int, names ...string) string {
	for _, name := range names {
		if i, ok := idx[name]; ok && i < len(row) {
			if v := strings.TrimSpace(row[i]); v != "" {
				return v
			}
		}
	}
	return ""
}

func convertPositionsCSV(path string) (string, error) {
	header, rows, err := readCSVRecords(path)
	if err != nil {
		return "", err
	}
	idx := colIndex(header)
	var b strings.Builder
	b.WriteString("## Experience\n")
	for _, row := range rows {
		title := cell(row, idx, "title")
		company := cell(row, idx, "company name", "company")
		if title == "" && company == "" {
			continue
		}
		start := cell(row, idx, "started on", "start date")
		end := cell(row, idx, "finished on", "end date")
		fmt.Fprintf(&b, "\n### %s @ %s (%s - %s)\n", title, company, start, end)
		if desc := cell(row, idx, "description"); desc != "" {
			for _, line := range strings.Split(desc, "\n") {
				if t := strings.TrimSpace(line); t != "" {
					fmt.Fprintf(&b, "- %s\n", strings.TrimPrefix(t, "- "))
				}
			}
		}
	}
	return b.String(), nil
}

func convertSkillsCSV(path string) (string, error) {
	header, rows, err := readCSVRecords(path)
	if err != nil {
		return "", err
	}
	idx := colIndex(header)
	var b strings.Builder
	b.WriteString("## Skills\n")
	for _, row := range rows {
		if name := cell(row, idx, "name", "skill"); name != "" {
			fmt.Fprintf(&b, "- %s | exposure\n", name)
		}
	}
	return b.String(), nil
}

func convertEducationCSV(path string) (string, error) {
	header, rows, err := readCSVRecords(path)
	if err != nil {
		return "", err
	}
	idx := colIndex(header)
	var b strings.Builder
	b.WriteString("## Education\n")
	for _, row := range rows {
		school := cell(row, idx, "school name", "institution")
		degree := cell(row, idx, "degree name", "degree")
		if school == "" && degree == "" {
			continue
		}
		fmt.Fprintf(&b, "\n### %s @ %s\n", degree, school)
		if notes := cell(row, idx, "notes", "activities"); notes != "" {
			fmt.Fprintf(&b, "%s\n", notes)
		}
	}
	return b.String(), nil
}

func convertConnectionsCSV(path string) (string, error) {
	header, rows, err := readCSVRecords(path)
	if err != nil {
		return "", err
	}
	idx := colIndex(header)
	var b strings.Builder
	b.WriteString("## Connections\n")
	for _, row := range rows {
		first := cell(row, idx, "first name")
		last := cell(row, idx, "last name")
		company := cell(row, idx, "company")
		pos := cell(row, idx, "position")
		if first == "" && last == "" && company == "" {
			continue
		}
		fmt.Fprintf(&b, "- %s %s | %s | %s\n", first, last, pos, company)
	}
	return b.String(), nil
}

type jsonResume struct {
	Basics struct {
		Name     string `json:"name"`
		Email    string `json:"email"`
		Phone    string `json:"phone"`
		URL      string `json:"url"`
		Location struct {
			CountryCode string `json:"countryCode"`
			City        string `json:"city"`
		} `json:"location"`
		Profiles []struct {
			Network string `json:"network"`
			URL     string `json:"url"`
		} `json:"profiles"`
	} `json:"basics"`
	Work []struct {
		Name       string   `json:"name"`
		Position   string   `json:"position"`
		StartDate  string   `json:"startDate"`
		EndDate    string   `json:"endDate"`
		Summary    string   `json:"summary"`
		Highlights []string `json:"highlights"`
	} `json:"work"`
	Skills []struct {
		Name string `json:"name"`
	} `json:"skills"`
	Education []struct {
		Institution string `json:"institution"`
		StudyType   string `json:"studyType"`
		Area        string `json:"area"`
	} `json:"education"`
}

func convertJSONResume(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read json resume: %w", err)
	}
	var jr jsonResume
	if err := json.Unmarshal(data, &jr); err != nil {
		return "", fmt.Errorf("decode json resume: %w", err)
	}
	var b strings.Builder
	b.WriteString("## Identity\n")
	if jr.Basics.Name != "" {
		fmt.Fprintf(&b, "Full Name: %s\n", jr.Basics.Name)
	}
	if jr.Basics.Email != "" {
		fmt.Fprintf(&b, "Email: %s\n", jr.Basics.Email)
	}
	if jr.Basics.Phone != "" {
		fmt.Fprintf(&b, "Phone: %s\n", jr.Basics.Phone)
	}
	if jr.Basics.Location.CountryCode != "" {
		fmt.Fprintf(&b, "Residence Country: %s\n", jr.Basics.Location.CountryCode)
	}
	if jr.Basics.URL != "" || len(jr.Basics.Profiles) > 0 {
		b.WriteString("\n## Links\n")
		if jr.Basics.URL != "" {
			fmt.Fprintf(&b, "Website: %s\n", jr.Basics.URL)
		}
		for _, p := range jr.Basics.Profiles {
			if p.Network != "" && p.URL != "" {
				fmt.Fprintf(&b, "%s: %s\n", p.Network, p.URL)
			}
		}
	}
	if len(jr.Skills) > 0 {
		b.WriteString("\n## Skills\n")
		for _, s := range jr.Skills {
			if s.Name != "" {
				fmt.Fprintf(&b, "- %s | project\n", s.Name)
			}
		}
	}
	if len(jr.Work) > 0 {
		b.WriteString("\n## Experience\n")
		for _, w := range jr.Work {
			fmt.Fprintf(&b, "\n### %s @ %s (%s - %s)\n", w.Position, w.Name, w.StartDate, w.EndDate)
			for _, h := range w.Highlights {
				fmt.Fprintf(&b, "- %s\n", h)
			}
		}
	}
	if len(jr.Education) > 0 {
		b.WriteString("\n## Education\n")
		for _, e := range jr.Education {
			fmt.Fprintf(&b, "\n### %s %s @ %s\n", e.StudyType, e.Area, e.Institution)
		}
	}
	return b.String(), nil
}
