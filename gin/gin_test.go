package tracovagin

import (
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/tracova/tracova-go"
)

func TestMiddleware(t *testing.T) {
	bodies := make(chan string, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		zr, _ := gzip.NewReader(r.Body)
		b, _ := io.ReadAll(zr)
		bodies <- string(b)
	}))
	defer srv.Close()
	if err := tracova.Init(tracova.Options{DSN: strings.Replace(srv.URL, "://", "://k@", 1) + "/p", Release: "1"}); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(gin.RecoveryWithWriter(io.Discard), Middleware())
	r.GET("/orders/:id", func(*gin.Context) { panic("boom") })
	r.GET("/fail", func(c *gin.Context) { _ = c.AbortWithError(500, errors.New("db down")) })
	for _, p := range []string{"/orders/7", "/fail"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		if w.Code != 500 {
			t.Errorf("%s answered %d", p, w.Code)
		}
	}
	if !tracova.Close(3 * time.Second) {
		t.Fatal("not flushed")
	}
	close(bodies)
	all := ""
	for b := range bodies {
		all += b
	}
	for _, s := range []string{`"transaction":"GET /orders/:id"`, `"value":"boom"`, `"value":"db down"`, `"crashed":1`, `"errored":1`} {
		if !strings.Contains(all, s) {
			t.Errorf("missing %s in %s", s, all)
		}
	}
}
