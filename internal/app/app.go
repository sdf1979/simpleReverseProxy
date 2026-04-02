package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	_cfg "github.com/sdf1979/config"
)

type Config struct {
	URLs                 []string `json:"urls"`
	Timeout              int      `json:"timeout_seconds"`
	Port                 int      `json:"port"`
	MaxConcurentRequests int      `json:"max_concurrent_requests"`
}

type WrappedResponse struct {
	Success  int    `json:"success"` // 1 or 0
	Response string `json:"response,omitempty"`
	Error    string `json:"error,omitempty"`
}

var activeRequests int
var mu sync.Mutex
var isHandleFuncReguster bool

const version = "1.0.1"

func Run(ctx context.Context) {
	config, err := _cfg.LoadConfig[Config]()
	if err != nil {
		slog.Error("failed to load config: " + err.Error())
		os.Exit(1)
	}

	if !isHandleFuncReguster {
		http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			handler(w, r, config, &activeRequests, &mu)
		})
		isHandleFuncReguster = true
	}

	server := &http.Server{
		Addr:    fmt.Sprintf(":%d", config.Port),
		Handler: nil,
	}

	serverErrors := make(chan error, 1)
	go func() {
		slog.Info(fmt.Sprintf("server ver. %s is listening on :%d", version, config.Port))
		serverErrors <- server.ListenAndServe()
	}()

	select {
	case err := <-serverErrors:
		slog.Error(fmt.Sprintf("server ver. %s error: %v", version, err))
	case <-ctx.Done():
		ctxTimeout, cancel := context.WithTimeout(context.Background(), 1*time.Second)
		defer cancel()

		if err := server.Shutdown(ctxTimeout); err != nil {
			slog.Error(fmt.Sprintf("graceful shutdown failed: %v", err))
			if err := server.Close(); err != nil {
				slog.Error(fmt.Sprintf("forced shutdown failed: %v", err))
			}
		}
		slog.Info(fmt.Sprintf("server ver. %s stopped", version))
	}
}

func GetVersion() string {
	return version
}

func handler(w http.ResponseWriter, r *http.Request, config *Config, activeRequests *int, mu *sync.Mutex) {
	mu.Lock()
	if *activeRequests >= config.MaxConcurentRequests {
		mu.Unlock()
		slog.Error("Too many requests")
		http.Error(w, "Too many requests", http.StatusTooManyRequests)
		return
	}
	*activeRequests++
	mu.Unlock()

	defer func() {
		mu.Lock()
		*activeRequests--
		mu.Unlock()
	}()

	body, err := io.ReadAll(r.Body)
	if err != nil {
		slog.Error("Error reading request body")
		http.Error(w, "Error reading request body", http.StatusInternalServerError)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(config.Timeout)*time.Second)
	defer cancel()

	client := &http.Client{
		Timeout: time.Duration(config.Timeout) * time.Second,
	}

	ch := make(chan WrappedResponse, len(config.URLs))
	var wg sync.WaitGroup

	for _, url := range config.URLs {
		wg.Add(1)
		go fetch(ctx, fmt.Sprintf("%s%s", url, r.URL.Path), body, client, ch, &wg)
	}

	wg.Wait()
	close(ch)

	response := make([]WrappedResponse, 0, len(ch))
	for responseChan := range ch {
		response = append(response, responseChan)
	}

	jsonData, err := json.Marshal(response)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Write([]byte(jsonData))
}

func fetch(ctx context.Context, url string, body []byte, client *http.Client, ch chan<- WrappedResponse, wg *sync.WaitGroup) {
	defer wg.Done()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewBuffer(body))
	if err != nil {
		msg := fmt.Sprintf("Error creating request: %s", err.Error())
		slog.Error(msg)
		ch <- errorResponse(msg)
		return
	}

	resp, err := client.Do(req)
	if err != nil {
		msg := fmt.Sprintf("Error fetching %s: %s", url, err.Error())
		slog.Error(msg)
		ch <- errorResponse(msg)
		return
	}
	defer resp.Body.Close()

	bodyResp, err := io.ReadAll(resp.Body)
	if err != nil {
		msg := fmt.Sprintf("Error reading response from %s: %s", url, err.Error())
		slog.Error(msg)
		ch <- errorResponse(msg)
		return
	}

	if resp.StatusCode != http.StatusOK {
		msg := fmt.Sprintf("Response code: %d %s: %s", resp.StatusCode, url, bodyResp)
		slog.Error(msg)
		ch <- errorResponse(msg)
		return
	}

	ch <- successResponse(bodyResp)
}

func successResponse(resp json.RawMessage) WrappedResponse {
	return WrappedResponse{
		Success:  1,
		Response: string(resp),
	}
}

func errorResponse(errText string) WrappedResponse {
	return WrappedResponse{
		Success: 0,
		Error:   errText,
	}
}
