package hub

import (
	"fmt"
	"testing"
	"time"
)

func TestLimiterBlocksAfterFiveFailuresPerUser(t *testing.T) {
	clk := newClock()
	l := NewLoginLimiter(clk.now)
	for i := 0; i < 5; i++ {
		if ok, _ := l.Allow("1.1.1.1", "alice"); !ok {
			t.Fatalf("attempt %d should be allowed", i+1)
		}
		l.Fail("1.1.1.1", "alice")
		clk.advance(time.Second)
	}
	ok, wait := l.Allow("1.1.1.1", "alice")
	if ok || wait <= 0 || wait > 15*time.Minute {
		t.Fatalf("want blocked with a sane wait, got ok=%v wait=%v", ok, wait)
	}
	// A different IP is blocked for the same username (distributed guessing).
	if ok, _ := l.Allow("2.2.2.2", "alice"); ok {
		t.Fatal("same username from another IP must still be blocked")
	}
	// A different user from that IP is fine.
	if ok, _ := l.Allow("2.2.2.2", "bob"); !ok {
		t.Fatal("other users must not be affected")
	}
}

func TestLimiterWindowSlidesAndSuccessResets(t *testing.T) {
	clk := newClock()
	l := NewLoginLimiter(clk.now)
	for i := 0; i < 5; i++ {
		l.Fail("ip", "u")
	}
	if ok, _ := l.Allow("ip", "u"); ok {
		t.Fatal("should be blocked")
	}
	clk.advance(15*time.Minute + time.Second)
	if ok, _ := l.Allow("ip", "u"); !ok {
		t.Fatal("window should have passed")
	}
	for i := 0; i < 4; i++ {
		l.Fail("ip", "u")
	}
	l.Success("u")
	for i := 0; i < 4; i++ {
		l.Fail("ip", "u")
	}
	if ok, _ := l.Allow("ip", "u"); !ok {
		t.Fatal("success must reset the username counter")
	}
}

func TestLimiterPerIPCapAndUnknownUsersAreLimitedToo(t *testing.T) {
	l := NewLoginLimiter(newClock().now)
	for i := 0; i < 20; i++ {
		// A different (maybe nonexistent) name each time: only the IP cap can stop this.
		name := fmt.Sprintf("guess%d", i)
		if ok, _ := l.Allow("9.9.9.9", name); !ok {
			t.Fatalf("attempt %d blocked too early", i)
		}
		l.Fail("9.9.9.9", name)
	}
	if ok, _ := l.Allow("9.9.9.9", "another"); ok {
		t.Fatal("IP must be blocked after 20 failures")
	}
	if ok, _ := l.Allow("8.8.8.8", "another"); !ok {
		t.Fatal("other IPs unaffected")
	}
}

func TestLimiterMemoryIsBounded(t *testing.T) {
	l := NewLoginLimiter(newClock().now)
	l.maxKeys = 100
	for i := 0; i < 1000; i++ {
		l.Fail(fmt.Sprintf("ip%d", i), fmt.Sprintf("user%d", i))
	}
	if len(l.failIP) > 100 || len(l.failUser) > 100 {
		t.Fatalf("maps grew to %d / %d", len(l.failIP), len(l.failUser))
	}
}
