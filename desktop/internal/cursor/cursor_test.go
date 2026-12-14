package cursor

import "testing"

func TestStateFromInfo(t *testing.T) {
	lookup := func(h uintptr) (string, bool) {
		if h == 0x1234 {
			return "text", true
		}
		return "", false
	}

	t.Run("cursorShowing known handle", func(t *testing.T) {
		st := stateFromInfo(cursorInfo{
			flags:   cursorShowing,
			hCursor: 0x1234,
			ptX:     120,
			ptY:     240,
		}, lookup)
		if !st.Visible || st.CSS != "text" || st.X != 120 || st.Y != 240 {
			t.Fatalf("unexpected state: %+v", st)
		}
	})

	t.Run("cursorShowing unknown handle", func(t *testing.T) {
		st := stateFromInfo(cursorInfo{
			flags:   cursorShowing,
			hCursor: 0x9999,
			ptX:     10,
			ptY:     20,
		}, lookup)
		if !st.Visible || st.CSS != "default" || st.X != 10 || st.Y != 20 {
			t.Fatalf("unexpected state: %+v", st)
		}
	})

	t.Run("cursorSuppressed with zero handle stays visible", func(t *testing.T) {
		st := stateFromInfo(cursorInfo{
			flags:   cursorSuppressed,
			hCursor: 0,
			ptX:     338,
			ptY:     1077,
		}, lookup)
		if !st.Visible || st.CSS != "default" || st.X != 338 || st.Y != 1077 {
			t.Fatalf("unexpected state: %+v", st)
		}
	})

	t.Run("cursorSuppressed with known handle keeps mapped CSS", func(t *testing.T) {
		st := stateFromInfo(cursorInfo{
			flags:   cursorSuppressed,
			hCursor: 0x1234,
			ptX:     500,
			ptY:     600,
		}, lookup)
		if !st.Visible || st.CSS != "text" || st.X != 500 || st.Y != 600 {
			t.Fatalf("unexpected state: %+v", st)
		}
	})

	t.Run("flags zero is hidden", func(t *testing.T) {
		st := stateFromInfo(cursorInfo{
			flags:   0,
			hCursor: 0x1234,
			ptX:     50,
			ptY:     60,
		}, lookup)
		if st.Visible || st.CSS != "none" || st.X != 50 || st.Y != 60 {
			t.Fatalf("unexpected state: %+v", st)
		}
	})
}
