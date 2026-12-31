package gcp

import "testing"

// user-data is for cloud-init, which Google's Ubuntu images have and its Debian
// ones have not. A startup-script runs on either.
func TestUserDataIsForImagesWithCloudInit(t *testing.T) {
	for image, want := range map[string]string{
		"projects/ubuntu-os-cloud/global/images/family/ubuntu-2404-lts-amd64":                      "#cloud-config",
		"https://www.googleapis.com/compute/v1/projects/cos-cloud/global/images/family/cos-stable": "#cloud-config",
		"projects/debian-cloud/global/images/debian-12":                                            "",
	} {
		body := map[string]any{
			"disks":    []any{map[string]any{"boot": true, "initializeParams": map[string]any{"sourceImage": image}}},
			"metadata": map[string]any{"items": []any{map[string]any{"key": "user-data", "value": "#cloud-config"}}},
		}
		if got := instanceCloudInit(body); got != want {
			t.Errorf("%s: %q", image, got)
		}
	}
}
