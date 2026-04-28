package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"
)

//go:embed templates/*
var viewsFS embed.FS

var firingAlertsMessageIDs sync.Map

func main() {
	ctx := context.Background()

	if len(os.Args) < 2 {
		slog.ErrorContext(ctx, fmt.Sprintf("Usage: %s <listen_addr>", os.Args[0]))
		os.Exit(1)
	}
	listenAddr := os.Args[1]

	srv := &http.Server{
		Addr:         listenAddr,
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 10 * time.Second,
		IdleTimeout:  120 * time.Second,
		Handler:      http.HandlerFunc(grafanaWebhookHandler),
	}

	slog.Info("Server starting", slog.Any("addr", listenAddr))
	go func() {
		err := srv.ListenAndServe()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.ErrorContext(ctx, "Error starting server", slog.Any("error", err))
			os.Exit(1)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	<-ctx.Done()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.ErrorContext(ctx, "Server forced to shutdown", slog.Any("error", err))
	}
}

func grafanaWebhookHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	botId, botToken, ok := r.BasicAuth()
	if !ok {
		http.Error(w, "Missing Authorization Header (botId:botToken)", http.StatusUnauthorized)
		return
	}

	chatId := r.Header.Get("X-Chat-Id")
	if chatId == "" {
		http.Error(w, "Missing X-Chat-Id header", http.StatusBadRequest)
		return
	}
	logger := slog.With(slog.Any("tgChatId", chatId))

	var data GrafanaWebhook
	err := json.NewDecoder(r.Body).Decode(&data)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to decode request body JSON", slog.Any("error", err))
		http.Error(w, "Failed to decode request body JSON", http.StatusBadRequest)
		return
	}

	var merr error
	for _, alert := range data.Alerts {
		logger := logger.With(slog.Any("alertFingerprint", alert.Fingerprint))

		message, err := formatTgMessage(alert)
		if err != nil {
			logger.ErrorContext(ctx, "Failed to format tg alert message", slog.Any("error", err))
			merr = errors.Join(merr,
				fmt.Errorf("failed to format tg alert message: %w, alertFingerprint: %s", err, alert.Fingerprint))
			continue
		}

		err = sendToTg(ctx, botId, botToken, chatId, message)
		if err != nil {
			logger.ErrorContext(ctx, "Error sending message to tg", slog.Any("error", err))
			merr = errors.Join(merr,
				fmt.Errorf("error sending message to tg: %w, alertFingerprint: %s", err, alert.Fingerprint))
			continue
		}
	}

	if merr != nil {
		http.Error(w, "Error sending message to tg: "+merr.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func sendToTg(ctx context.Context, botId, botToken, channelId string, message string) error {
	apiURL := fmt.Sprintf("https://api.telegram.org/bot%s:%s/sendMessage", botId, botToken)

	data := make(url.Values)
	data.Set("chat_id", channelId)
	data.Set("text", message)
	data.Set("parse_mode", "HTML")
	data.Set("disable_web_page_preview", "true") // Чтобы ссылки не создавали огромные превью

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, strings.NewReader(data.Encode()))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return fmt.Errorf("do request: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))

	if resp.StatusCode > 299 {
		return fmt.Errorf("response with unsuccessful status code %d, body %s", resp.StatusCode, body)
	}

	return nil
}

func formatTgMessage(alert GrafanaAlert) (string, error) {
	var out strings.Builder
	err := template.Must(template.ParseFS(viewsFS, "templates/tg_message.tmpl")).Execute(&out, alert)
	if err != nil {
		return "", fmt.Errorf("parse tg_message.tmpl template: %w", err)
	}

	return out.String(), nil
}
