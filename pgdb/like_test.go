package pgdb

import (
	"context"
	"strings"
	"testing"
)

func TestEscapeLikeNeutralizesWildcardsAndEscapeChar(t *testing.T) {
	in := `100%_off\path`
	want := `100\%\_off\\path`
	if got := escapeLike(in); got != want {
		t.Fatalf("escapeLike(%q) = %q, want %q", in, got, want)
	}
	// Пользовательский ввод не должен превращаться в шаблон LIKE с % или _.
	patterns := likePatterns([]string{"100%_off"}, false)
	for _, p := range patterns {
		if strings.Contains(p, `100%_off`) {
			t.Fatalf("неэкранированный шаблон: %q", p)
		}
		if !strings.Contains(p, `100\%\_off`) {
			t.Fatalf("шаблон потерял экранирование: %q", p)
		}
	}
}

func TestMatchingKeysContextRespectsCancelledContext(t *testing.T) {
	db := &DB{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := db.MatchingKeysContext(ctx, []string{"matrix"}, false, 0); len(got) != 0 {
		t.Fatalf("MatchingKeysContext with cancelled ctx returned %v", got)
	}
}
