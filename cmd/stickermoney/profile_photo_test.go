package main

import "testing"

func TestAllowedProfilePhotoURL(t *testing.T) {
	for _, tc := range []struct {
		url     string
		allowed bool
	}{
		{"https://pps.whatsapp.net/photo", true},
		{"https://scontent.fbcdn.net:443/photo", true},
		{"http://pps.whatsapp.net/photo", false},
		{"https://pps.whatsapp.net.example.test/photo", false},
		{"https://user@pps.whatsapp.net/photo", false},
		{"https://pps.whatsapp.net:81/photo", false},
		{"https://127.0.0.1/photo", false},
	} {
		if got := allowedProfilePhotoURL(tc.url); got != tc.allowed {
			t.Errorf("%s: %v", tc.url, got)
		}
	}
}
