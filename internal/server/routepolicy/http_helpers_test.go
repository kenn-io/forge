package routepolicy

import (
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWriteJSONReportsValueThatDoesNotEncode(t *testing.T) {
	t.Parallel()
	recorder := httptest.NewRecorder()

	WriteJSON(recorder, http.StatusOK, map[string]float64{"ratio": math.NaN()})

	assert.Equal(t, http.StatusInternalServerError, recorder.Code)
	assert.Equal(t, "application/problem+json", recorder.Header().Get("Content-Type"))
	assert.Contains(t, recorder.Body.String(), `"code":"internalError"`)
}

func TestWriteJSONKeepsStatusForTextThatIsNotUTF8(t *testing.T) {
	t.Parallel()
	recorder := httptest.NewRecorder()

	WriteJSON(recorder, http.StatusCreated, map[string]string{"note": "caf\xe9"})

	assert.Equal(t, http.StatusCreated, recorder.Code)
	assert.Equal(t, "application/json", recorder.Header().Get("Content-Type"))
	assert.JSONEq(t, `{"note":"caf\ufffd"}`, recorder.Body.String())
}
