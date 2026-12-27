package cache

import (
	"testing"
	"time"
)

func TestQuestionCodesTTL_SmallPoolsExpireSoon(t *testing.T) {
	if got := questionCodesTTL(smallPoolSize - 1); got != 10*time.Minute {
		t.Errorf("small pool ttl = %v, want 10m", got)
	}
	if got := questionCodesTTL(smallPoolSize); got != 2*time.Hour {
		t.Errorf("full pool ttl = %v, want 2h", got)
	}
}
