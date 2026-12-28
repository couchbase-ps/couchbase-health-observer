package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseActuators(t *testing.T) {
	cases := []struct {
		name    string
		list    string
		want    Actuators
		wantErr string
	}{
		{"empty is observe only", "", Actuators{}, ""},
		{"k8s only", "k8s", Actuators{K8s: true}, ""},
		{"webhook only", "webhook", Actuators{Webhook: true}, ""},
		{"both", "k8s,webhook", Actuators{K8s: true, Webhook: true}, ""},
		{"spaces and order ignored", " webhook , k8s ", Actuators{K8s: true, Webhook: true}, ""},
		{"empty entries ignored", "k8s,,", Actuators{K8s: true}, ""},
		{"unknown value errors", "k8s,sns", Actuators{}, `unknown actuator "sns"`},
		{"old mode value errors", "active", Actuators{}, `unknown actuator "active"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseActuators(tc.list)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("parseActuators(%q) error = %v, want %q", tc.list, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseActuators(%q): %v", tc.list, err)
			}
			if got != tc.want {
				t.Errorf("actuators = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestActuatorsAnyAndList(t *testing.T) {
	if (Actuators{}).Any() {
		t.Error("empty set reported Any() true")
	}
	both := Actuators{K8s: true, Webhook: true}
	if !both.Any() {
		t.Error("populated set reported Any() false")
	}
	if want := []string{"k8s", "webhook"}; !reflect.DeepEqual(both.List(), want) {
		t.Errorf("List() = %v, want %v", both.List(), want)
	}
	if want := []string{"webhook"}; !reflect.DeepEqual((Actuators{Webhook: true}).List(), want) {
		t.Errorf("List() = %v, want %v", (Actuators{Webhook: true}).List(), want)
	}
}
