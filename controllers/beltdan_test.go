package controllers

import (
	"main/entity"
	"testing"
)

func TestCleanNewBeltDan(t *testing.T) {
	tests := []struct {
		name    string
		in      entity.Belt
		wantDan int
		wantOK  bool
	}{
		{"black keeps its dan", entity.Belt{Color: "black", Dan: 2}, 2, true},
		{"black without a dan is allowed", entity.Belt{Color: "black"}, 0, true},
		{"top of the range", entity.Belt{Color: "black", Dan: maxDan}, maxDan, true},
		{"too high", entity.Belt{Color: "black", Dan: maxDan + 1}, 0, false},
		{"negative", entity.Belt{Color: "black", Dan: -1}, 0, false},
		{"other colours never carry a dan", entity.Belt{Color: "brown", Dan: 3}, 0, true},
		{"and are not range-checked", entity.Belt{Color: "brown", Dan: 99}, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			belt := tt.in
			ok := cleanNewBeltDan(&belt)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if ok && belt.Dan != tt.wantDan {
				t.Errorf("dan = %d, want %d", belt.Dan, tt.wantDan)
			}
		})
	}
}

func TestApplyBeltDan(t *testing.T) {
	two, eleven, zero := 2, 11, 0
	black := entity.Belt{Color: "black", Dan: 1}
	brown := entity.Belt{Color: "brown"}

	tests := []struct {
		name      string
		existing  entity.Belt
		newColor  string
		requested *int
		wantOK    bool
		wantDan   interface{} // nil: the column is left alone
	}{
		{"sets the dan on a black belt", black, "", &two, true, 2},
		{"colour sent along with the dan", black, "black", &two, true, 2},
		{"no dan sent leaves it as it was", black, "", nil, true, nil},
		{"can clear the dan back to unstated", black, "", &zero, true, 0},
		{"out of range is refused", black, "", &eleven, false, nil},
		{"turning a belt black can set the dan", brown, "black", &two, true, 2},
		{"turning a belt black without a dan leaves it unstated", brown, "black", nil, true, nil},
		{"turning a black belt into another colour clears the dan", black, "brown", &two, true, 0},
		{"a non-black belt stays at 0", brown, "", &two, true, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			updates := map[string]interface{}{}
			ok := applyBeltDan(updates, tt.existing, tt.newColor, tt.requested)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if !ok {
				return
			}
			got, present := updates["dan"]
			if tt.wantDan == nil {
				if present {
					t.Errorf("dan should be left alone, got %v", got)
				}
				return
			}
			if !present || got != tt.wantDan {
				t.Errorf("dan = %v (present %v), want %v", got, present, tt.wantDan)
			}
		})
	}
}
