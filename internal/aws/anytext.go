package aws

import (
	"encoding/json"
	"unicode/utf8"
)

// anyText is text that may be bytes. User data is usually a script, and it is
// gzip where Terraform's cloudinit_config made it: kept as JSON text, each byte
// that is no UTF-8 would come back as another one.
type anyText string

func (t anyText) MarshalJSON() ([]byte, error) {
	if utf8.ValidString(string(t)) {
		return json.Marshal(string(t))
	}
	return json.Marshal(map[string][]byte{"base64": []byte(t)})
}

func (t *anyText) UnmarshalJSON(raw []byte) error {
	if len(raw) > 0 && raw[0] == '{' {
		var bytes map[string][]byte
		err := json.Unmarshal(raw, &bytes)
		*t = anyText(bytes["base64"])
		return err
	}
	return json.Unmarshal(raw, (*string)(t))
}
