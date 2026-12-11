package state

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestKey_Validate(t *testing.T) {
	tests := []struct {
		name    string
		key     Key
		wantErr string
	}{
		{
			name: "ok",
			key:  Key{Owner: "ze0s", Name: "autobrr"},
		},
		{
			name: "second_instance",
			key:  Key{Owner: "ze0s", Name: "qbittorrent-racing"},
		},
		{
			name: "name_starts_with_digit",
			key:  Key{Owner: "ze0s", Name: "2fauth"},
		},
		{
			name: "owner_with_dot_and_dollar",
			key:  Key{Owner: "media.user$", Name: "autobrr"},
		},
		{
			name: "name_at_length_limit",
			key:  Key{Owner: "ze0s", Name: strings.Repeat("a", 63)},
		},
		{
			name:    "name_too_long",
			key:     Key{Owner: "ze0s", Name: strings.Repeat("a", 64)},
			wantErr: "invalid instance name",
		},
		{
			name:    "name_empty",
			key:     Key{Owner: "ze0s"},
			wantErr: "invalid instance name",
		},
		{
			name:    "name_uppercase",
			key:     Key{Owner: "ze0s", Name: "Autobrr"},
			wantErr: "invalid instance name",
		},
		{
			name:    "name_leading_hyphen",
			key:     Key{Owner: "ze0s", Name: "-autobrr"},
			wantErr: "invalid instance name",
		},
		{
			name:    "name_escapes_directory",
			key:     Key{Owner: "ze0s", Name: "../autobrr"},
			wantErr: "invalid instance name",
		},
		{
			name:    "name_dot",
			key:     Key{Owner: "ze0s", Name: "."},
			wantErr: "invalid instance name",
		},
		{
			// An app that is installed once for the machine.
			name: "no_owner",
			key:  Key{Name: "nginx"},
		},
		{
			name:    "no_owner_and_no_name",
			key:     Key{},
			wantErr: "invalid instance name",
		},
		{
			// The directory of the instances with no owner is no owner's.
			name:    "owner_is_the_machine_directory",
			key:     Key{Owner: machineDir, Name: "nginx"},
			wantErr: "invalid instance owner",
		},
		{
			name:    "owner_escapes_directory",
			key:     Key{Owner: "..", Name: "autobrr"},
			wantErr: "invalid instance owner",
		},
		{
			name:    "owner_with_separator",
			key:     Key{Owner: "ze0s/x", Name: "autobrr"},
			wantErr: "invalid instance owner",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.key.Validate()
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)

				return
			}

			assert.NoError(t, err)
		})
	}
}

func TestKey_String(t *testing.T) {
	assert.Equal(t, "ze0s/autobrr", Key{Owner: "ze0s", Name: "autobrr"}.String())
	assert.Equal(t, "nginx", Key{Name: "nginx"}.String())
}
