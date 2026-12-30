package simple

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

type Item struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// Client is the author's own client of the store. ErrRefused and ErrNotFound are answers of the store: nothing changed.
type Client interface {
	Get(ctx context.Context, id string) (Item, error)
	Post(ctx context.Context, text string) (Item, error)
	Delete(ctx context.Context, id string) error
}

var ErrRefused = errors.New("the store refused it")

var ErrNotFound = errors.New("the store does not have it")

type HTTP struct{ URL string }

func (h HTTP) Get(ctx context.Context, id string) (Item, error) {
	var i Item
	err := h.do(ctx, "GET", "/items/"+id, nil, &i)
	return i, err
}

func (h HTTP) Post(ctx context.Context, text string) (Item, error) {
	var i Item
	err := h.do(ctx, "POST", "/items", Item{Text: text}, &i)
	return i, err
}

func (h HTTP) Delete(ctx context.Context, id string) error {
	return h.do(ctx, "DELETE", "/items/"+id, nil, nil)
}

func (h HTTP) do(ctx context.Context, method, path string, body, into any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, h.URL+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusNotFound:
		return ErrNotFound
	case res.StatusCode >= http.StatusBadRequest && res.StatusCode < http.StatusInternalServerError &&
		res.StatusCode != http.StatusRequestTimeout:
		return ErrRefused
	case res.StatusCode >= http.StatusMultipleChoices:
		return fmt.Errorf("the store answered %d", res.StatusCode)
	case into == nil:
		return nil
	}
	return json.NewDecoder(res.Body).Decode(into)
}
