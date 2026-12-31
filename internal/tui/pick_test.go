package tui

import (
	"errors"
	"os"
	"testing"
)

func TestPickFromListNonInteractive(t *testing.T) {
	r, _, _ := os.Pipe()
	_, err := PickFromListWith(r, os.Stdout, "주문 선택", []Item{{ID: "1", Label: "a"}})
	if !errors.Is(err, ErrNotInteractive) {
		t.Fatalf("want ErrNotInteractive, got %v", err)
	}
}

func TestPickFromListEmpty(t *testing.T) {
	// interactive 여부와 무관하게 빈 목록은 에러
	_, err := PickFromList("x", nil)
	if err == nil {
		t.Fatal("empty list must error")
	}
}

func TestPickOptionsCleansLabelsOnly(t *testing.T) {
	got := pickOptions([]Item{{ID: "id\n1", Label: "가짜\x1b[2J\n폴더"}})[0]
	if got.Key != "가짜 [2J 폴더" || got.Value != "id\n1" {
		t.Fatalf("option = %q, %q", got.Key, got.Value)
	}
}
