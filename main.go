package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gen2brain/beeep"
)

const discordWebhookURL = "YOUR_DISCORD_WEBHOOK_URL_HERE"

const (
	ColorReset  = "\033[0m"
	ColorRed    = "\033[31m"
	ColorGreen  = "\033[32m"
	ColorYellow = "\033[33m"
)

type Task struct {
	URL   string
	Delay time.Duration
	Proxy string
}

type DiscordPayload struct {
	Content string `json:"content"`
}

func loadTasks(path string) ([]Task, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	r := csv.NewReader(f)
	records, err := r.ReadAll()
	if err != nil {
		return nil, err
	}

	var tasks []Task
	for i, rec := range records {
		if i == 0 {
			continue
		}
		if len(rec) < 2 {
			continue
		}

		delayMs, err := strconv.Atoi(strings.TrimSpace(rec[1]))
		if err != nil {
			return nil, fmt.Errorf("row %d invalid delay: %w", i, err)
		}

		var proxy string
		if len(rec) >= 3 {
			proxy = strings.TrimSpace(rec[2])
		}

		tasks = append(tasks, Task{
			URL:   strings.TrimSpace(rec[0]),
			Delay: time.Duration(delayMs) * time.Millisecond,
			Proxy: proxy,
		})
	}

	return tasks, nil
}

func openBrowser(target string) error {
	var cmd string
	var args []string

	switch runtime.GOOS {
	case "windows":
		cmd = "cmd"
		args = []string{"/c", "start", target}
	case "darwin":
		cmd = "open"
		args = []string{target}
	default:
		cmd = "xdg-open"
		args = []string{target}
	}

	return exec.Command(cmd, args...).Start()
}

func showCaptchaPopup(target string) {
	title := "Captcha detected"
	msg := "Captcha detected on: " + target

	if err := beeep.Notify(title, msg, ""); err != nil {
		log.Println("error showing notification:", err)
	}

	fmt.Println(ColorYellow, "[LOG]", target, "- Waiting captcha... Opening browser...", ColorReset)

	if err := openBrowser(target); err != nil {
		log.Println("error opening browser:", err)
	}
}

func sendDiscordWebhook(message string) {
	if discordWebhookURL == "" || discordWebhookURL == "YOUR_DISCORD_WEBHOOK_URL_HERE" {
		log.Println("[WARN] Discord webhook URL is not set, skipping webhook.")
		return
	}

	payload := DiscordPayload{Content: message}

	body, err := json.Marshal(payload)
	if err != nil {
		log.Println("error marshaling webhook payload:", err)
		return
	}

	req, err := http.NewRequest("POST", discordWebhookURL, bytes.NewBuffer(body))
	if err != nil {
		log.Println("error creating webhook request:", err)
		return
	}

	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{Timeout: 10 * time.Second}

	resp, err := client.Do(req)
	if err != nil {
		log.Println("error sending webhook:", err)
		return
	}
	defer resp.Body.Close()

	fmt.Println("[LOG] Sending webhook... status:", resp.Status)
}

func httpClientForProxy(proxyStr string) *http.Client {
	transport := &http.Transport{}
	if proxyStr != "" {
		u, err := url.Parse(proxyStr)
		if err != nil {
			log.Println("invalid proxy, ignoring:", proxyStr, "err:", err)
		} else {
			transport.Proxy = http.ProxyURL(u)
		}
	}
	return &http.Client{
		Transport: transport,
		Timeout:   15 * time.Second,
	}
}

// TODO: adapt these three functions to your real localhost queue responses.

func detectCaptcha(body []byte) bool {
	// Example: look for some keyword
	return bytes.Contains(bytes.ToLower(body), []byte("captcha"))
}

func parseRemaining(body []byte) (int, bool) {
	// Example placeholder.
	// Replace with real parsing of HTML/JSON from your queue server.
	// Return remaining seconds and true if you found it.
	return 0, false
}

func detectQueuePassed(body []byte) bool {
	// Example placeholder.
	// Replace with real condition (status == "passed", some HTML text, etc.).
	return false
}

func runTask(t Task, notify func(target string)) {
	fmt.Println("[LOG]", t.URL, "- Joining queue...")

	client := httpClientForProxy(t.Proxy)

	// 1) First request: join queue
	resp, err := client.Get(t.URL)
	if err != nil {
		fmt.Println(ColorRed, "[ERROR]", t.URL, "- Error joining queue:", err, ColorReset)
		return
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		fmt.Println(ColorRed, "[ERROR]", t.URL, "- Error reading response:", err, ColorReset)
		return
	}

	fmt.Println("[LOG]", t.URL, "- Initial response status:", resp.Status)

	hasCaptcha := detectCaptcha(body)
	remaining, ok := parseRemaining(body)

	if hasCaptcha {
		// 2–3) Captcha flow
		fmt.Println(ColorYellow, "[LOG]", t.URL, "- Captcha detected, waiting for manual solve...", ColorReset)
		notify(t.URL)

		for {
			time.Sleep(t.Delay)
			fmt.Println("[LOG]", t.URL, "- Checking queue after captcha...")

			resp2, err := client.Get(t.URL)
			if err != nil {
				fmt.Println(ColorRed, "[ERROR]", t.URL, "- Error rechecking queue:", err, ColorReset)
				return
			}
			body2, _ := io.ReadAll(resp2.Body)
			resp2.Body.Close()

			if !detectCaptcha(body2) {
				remaining, ok = parseRemaining(body2)
				if !ok {
					fmt.Println(ColorRed, "[ERROR]", t.URL, "- Could not detect remaining time after captcha.", ColorReset)
					return
				}
				break
			}
		}
	}

	if !ok {
		fmt.Println(ColorRed, "[ERROR]", t.URL, "- Could not detect remaining time, exiting.", ColorReset)
		return
	}

	// 4) Queue joined (we have remaining time)
	fmt.Println(ColorGreen, "[LOG]", t.URL, "- Queue joined. Initial remaining:", remaining, "seconds", ColorReset)

	// 5) Poll remaining time every Delay
	for {
		if remaining <= 0 {
			break
		}

		fmt.Println("[LOG]", t.URL, "- Remaining:", remaining, "seconds")
		time.Sleep(t.Delay)

		resp3, err := client.Get(t.URL)
		if err != nil {
			fmt.Println(ColorRed, "[ERROR]", t.URL, "- Error updating remaining time:", err, ColorReset)
			return
		}
		body3, _ := io.ReadAll(resp3.Body)
		resp3.Body.Close()

		if detectQueuePassed(body3) {
			break
		}

		remaining, ok = parseRemaining(body3)
		if !ok {
			fmt.Println(ColorRed, "[ERROR]", t.URL, "- Lost remaining time info, exiting.", ColorReset)
			return
		}
	}

	// 6) Queue passed → webhook
	fmt.Println(ColorGreen, "[LOG]", t.URL, "- Queue passed. Sending webhook...", ColorReset)
	sendDiscordWebhook("Queue passed for URL: " + t.URL)
}

func main() {
	tasks, err := loadTasks("tasks.csv")
	if err != nil {
		log.Fatal("error loading tasks:", err)
	}

	if len(tasks) == 0 {
		log.Fatal("no tasks found in tasks.csv")
	}

	fmt.Println("[LOG] Starting localhost queue bot...")
	fmt.Printf("[LOG] Total tasks: %d\n", len(tasks))

	var wg sync.WaitGroup

	for _, t := range tasks {
		wg.Add(1)
		go func(task Task) {
			defer wg.Done()
			runTask(task, showCaptchaPopup)
		}(t)
	}

	wg.Wait()
	fmt.Println("[LOG] All tasks finished.")
}
