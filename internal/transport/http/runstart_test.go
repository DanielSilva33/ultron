package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

type fakeStarts struct{ moves int }

func (f *fakeStarts) Starts(context.Context) (api.RunStarts, error) { return api.RunStarts{}, nil }
func (f *fakeStarts) Move(context.Context, api.StartMovesRequest) (api.StartMovesResponse, error) {
	f.moves++
	return api.StartMovesResponse{}, nil
}

func TestRunStartsMoveOnlyWithTheCuratingToken(t *testing.T) {
	f := &fakeStarts{}
	post := turnsRouter(t, Deps{Starts: f})
	for _, c := range domain.Classes {
		want := http.StatusForbidden
		if c.Allows(domain.CapCurate) {
			want = http.StatusOK
		}
		if got := post(c, api.RunStartsPath, `{"moves":[]}`); got != want {
			t.Errorf("%s token = %d, want %d", c, got, want)
		}
	}
	if got := post(domain.ClassOperator, api.RunStartsPath, `{"moves":[],"dry_run":true}`); got != http.StatusBadRequest || f.moves != 1 {
		t.Errorf("an unknown field = %d after %d moves", got, f.moves)
	}
}
