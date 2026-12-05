package dialog

import (
	"testing"

	"charm.land/bubbles/v2/textinput"
	"github.com/stretchr/testify/require"
)

// newTextRow builds a text-setting row with the given input value.
func newTextRow(key, value string) *modelSetting {
	input := textinput.New()
	input.SetValue(value)
	return &modelSetting{key: key, kind: modelSettingText, input: input}
}

func TestModelSettingsSave_FloatValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		rows    []*modelSetting
		wantErr string
		check   func(t *testing.T, action ActionModelSettings)
	}{
		{
			name:    "min_p rejects NaN",
			rows:    []*modelSetting{newTextRow("min_p", "NaN")},
			wantErr: "Min P must be a number between 0 and 1.",
		},
		{
			name:    "presence_penalty rejects NaN",
			rows:    []*modelSetting{newTextRow("presence_penalty", "NaN")},
			wantErr: "Presence Penalty must be a number between -2 and 2.",
		},
		{
			name: "min_p accepts inclusive bounds",
			rows: []*modelSetting{
				newTextRow("min_p", "0"),
				newTextRow("presence_penalty", "-2"),
			},
			check: func(t *testing.T, action ActionModelSettings) {
				require.NotNil(t, action.MinP)
				require.Equal(t, float64(0), *action.MinP)
				require.NotNil(t, action.PresencePenalty)
				require.Equal(t, float64(-2), *action.PresencePenalty)
			},
		},
		{
			name: "min_p rejects out of range",
			rows: []*modelSetting{newTextRow("min_p", "1.5")},
			wantErr: "Min P must be a number between 0 and 1.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := &ModelSettings{settings: tt.rows}
			action := m.save()
			if tt.wantErr != "" {
				require.Nil(t, action)
				require.Equal(t, tt.wantErr, m.err)
				return
			}
			require.NotNil(t, action)
			tt.check(t, action.(ActionModelSettings))
		})
	}
}