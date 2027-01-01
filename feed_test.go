package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFeedSendsTheTokenWithItsCookie(t *testing.T) {
	s := newSite(t)
	f := s.feed()
	sheets, err := f.allPrices(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	records, err := f.rates(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, sh := range sheets {
		n += len(sh.Records)
	}
	if len(sheets) != 5 || n != 259 || len(records) != 1599 {
		t.Errorf("%d sheets, %d series, %d rates", len(sheets), n, len(records))
	}
	want := []string{
		"GET /csrf",
		`POST /networkRate/get_prices {"paper":"MAP"}`,
		`POST /networkRate/get_prices {"paper":"MAPP"}`,
		`POST /networkRate/get_prices {"paper":"EMAP"}`,
		`POST /networkRate/get_prices {"paper":"DKJ"}`,
		`POST /networkRate/get_prices {"paper":"BABA"}`,
		"POST /retailInterest/get_all_data {}",
	}
	if !slices.Equal(s.requests, want) {
		t.Errorf("requests:\n%s", strings.Join(s.requests, "\n"))
	}
}

func TestFeedFetchesANewTokenOnceWhenRefused(t *testing.T) {
	s := newSite(t)
	s.reject = 1
	if _, err := s.feed().prices(context.Background(), "DKJ"); err != nil {
		t.Fatal(err)
	}
	if len(s.requests) != 4 || s.requests[2] != "GET /csrf" {
		t.Errorf("requests: %q", s.requests)
	}
	s = newSite(t)
	s.reject = 2
	_, err := s.feed().prices(context.Background(), "DKJ")
	if err == nil || !strings.Contains(err.Error(), `403 "csrf_failed"`) {
		t.Errorf("refused twice: %v", err)
	}
}

func TestFeedFailures(t *testing.T) {
	s := newSite(t)
	s.status["prices-EMAP"] = http.StatusInternalServerError
	if _, err := s.feed().allPrices(context.Background()); err == nil || !strings.Contains(err.Error(), "group EMAP") ||
		!strings.Contains(err.Error(), "500") {
		t.Errorf("a group that fails: %v", err)
	}

	s = newSite(t)
	delete(s.files, "prices-DKJ")
	if _, err := s.feed().allPrices(context.Background()); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("a group the site does not know: %v", err)
	}

	s = newSite(t)
	s.files["rates"] = []byte(`{"message":"maintenance","data":null}`)
	if _, err := s.feed().rates(context.Background()); err == nil || !strings.Contains(err.Error(), `"maintenance"`) {
		t.Errorf("a message other than ok: %v", err)
	}

	s = newSite(t)
	s.files["rates"] = []byte(`{"message":"ok","data":{"filter":[]}}`)
	if _, err := s.feed().rates(context.Background()); err == nil || !strings.Contains(err.Error(), "no list") {
		t.Errorf("no list: %v", err)
	}

	s = newSite(t)
	s.files["prices-MAP"] = []byte(`<html>Bad gateway</html>`)
	if _, err := s.feed().prices(context.Background(), "MAP"); err == nil || !strings.Contains(err.Error(), "no JSON") {
		t.Errorf("not JSON: %v", err)
	}
}

func TestFeedTakesALimitTokenBeforeEachRequest(t *testing.T) {
	s := newSite(t)
	f := s.feed()
	takes := 0
	retry := time.Date(2026, 11, 23, 7, 0, 0, 0, time.UTC)
	f.take = func() (bool, time.Time, error) {
		takes++
		return takes <= 2, retry, nil
	}
	_, err := f.allPrices(context.Background())
	var l *limited
	if !errors.As(err, &l) || !l.retryAt.Equal(retry) || takes != 3 || len(s.requests) != 2 {
		t.Errorf("%v after %d takes and %d requests", err, takes, len(s.requests))
	}
}
