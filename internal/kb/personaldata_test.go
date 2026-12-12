package kb

import "testing"

func TestParseSettings_PersonalData(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, yaml string
		want       PersonalDataMode
		bad        int
	}{
		{"absent", "branch: main\n", PersonalDataWarn, 0},
		{"empty file", "", PersonalDataWarn, 0},
		{"warn", "personal_data: warn\n", PersonalDataWarn, 0},
		{"block", "personal_data: block\n", PersonalDataBlock, 0},
		{"off", "personal_data: off\n", PersonalDataOff, 0},
		{"another value is left out", "personal_data: strict\n", PersonalDataWarn, 1},
		{"a list is left out", "personal_data: [block]\n", PersonalDataWarn, 1},
		{"null is left out", "personal_data:\n", PersonalDataWarn, 1},
		{"declared twice keeps the first", "personal_data: block\npersonal_data: off\n", PersonalDataBlock, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st, bad, err := ParseSettings([]byte(c.yaml))
			if err != nil {
				t.Fatal(err)
			}
			if got := st.PersonalData(); got != c.want {
				t.Errorf("mode = %q, want %q", got, c.want)
			}
			if len(bad) != c.bad {
				t.Errorf("malformed = %+v, want %d", bad, c.bad)
			}
		})
	}
}
