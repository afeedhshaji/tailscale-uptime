package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/joho/godotenv"
	"golang.org/x/oauth2/clientcredentials"
)

// ---------- Config ----------

type Config struct {
	Tailnet         string
	ClientID        string
	ClientSecret    string
	DiscordWebhook  string
	PollInterval    time.Duration
	OnlineFreshness time.Duration
}

func getConfig() (Config, error) {
	c := Config{
		Tailnet:         os.Getenv("TAILSCALE_TAILNET"),
		ClientID:        os.Getenv("TAILSCALE_OAUTH_ID"),
		ClientSecret:    os.Getenv("TAILSCALE_OAUTH_SECRET"),
		DiscordWebhook:  os.Getenv("DISCORD_WEBHOOK_URL"),
		PollInterval:    30 * time.Second,
		OnlineFreshness: 120 * time.Second,
	}
	if v := os.Getenv("POLL_INTERVAL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			c.PollInterval = d
		}
	}
	if v := os.Getenv("ONLINE_FRESHNESS"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			c.OnlineFreshness = d
		}
	}
	if c.Tailnet == "" {
		return c, errors.New("TAILSCALE_TAILNET is required")
	}
	if c.ClientID == "" {
		return c, errors.New("TAILSCALE_OAUTH_ID is required")
	}
	if c.ClientSecret == "" {
		return c, errors.New("TAILSCALE_OAUTH_SECRET is required")
	}
	if c.DiscordWebhook == "" {
		return c, errors.New("DISCORD_WEBHOOK_URL is required")
	}
	return c, nil
}

// ---------- Tailscale API models ----------

// DevicesResponse is a minimal shape for /api/v2/tailnet/{tailnet}/devices
type DevicesResponse struct {
	Devices []Device `json:"devices"`
}

type Device struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	LastSeen *time.Time `json:"lastSeen,omitempty"`
}

// ---------- Discord ----------

func sendDiscord(ctx context.Context, webhookURL, content string) error {
	payload := map[string]string{"content": content}
	body, _ := json.Marshal(payload)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("discord webhook returned %s", resp.Status)
	}
	return nil
}

// ---------- Tailscale client ----------

type TSClient struct {
	Tailnet string
	Client  *http.Client
}

func (c *TSClient) ListDevices() ([]Device, error) {
	url := fmt.Sprintf("https://api.tailscale.com/api/v2/tailnet/%s/devices", c.Tailnet)
	resp, err := c.Client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("tailscale api returned %s", resp.Status)
	}
	var dr DevicesResponse
	if err := json.NewDecoder(resp.Body).Decode(&dr); err != nil {
		return nil, err
	}
	return dr.Devices, nil
}

// ---------- Online logic & state tracking ----------

func isOnlineNow(d Device, freshness time.Duration) bool {
	// Fallback: consider online if lastSeen is recent.
	if d.LastSeen == nil {
		return false
	}
	return time.Since(*d.LastSeen) <= freshness
}

func deviceLabel(d Device) string {
	if d.Name != "" {
		name := strings.Split(d.Name, ".")[0]
		return fmt.Sprintf("%s (%s)", name, d.ID)
	}
	return d.ID
}

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	err := godotenv.Load()
	if err != nil {
		log.Println("No .env file found, falling back to system environment")
	}

	cfg, err := getConfig()
	if err != nil {
		log.Fatalf("config error: %v", err)
	}

	ctx := context.Background()

	var oauthConfig = &clientcredentials.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret,
		TokenURL:     "https://api.tailscale.com/api/v2/oauth/token",
	}

	ts := &TSClient{Tailnet: cfg.Tailnet, Client: oauthConfig.Client(ctx)}

	// Remember last known status per device ID.
	last := map[string]bool{}

	ticker := time.NewTicker(cfg.PollInterval)
	defer ticker.Stop()

	log.Printf("Monitoring tailnet %q every %s (freshness %s)…", cfg.Tailnet, cfg.PollInterval, cfg.OnlineFreshness)

	for {
		select {
		case <-ticker.C:
			devs, err := ts.ListDevices()
			if err != nil {
				log.Printf("error listing devices: %v", err)
				continue
			}

			nowKnown := map[string]struct{}{}
			for _, d := range devs {
				nowKnown[d.ID] = struct{}{}
				current := isOnlineNow(d, cfg.OnlineFreshness)
				prev, sawBefore := last[d.ID]
				if !sawBefore {
					msg := fmt.Sprintf("Bootstrapped: %s is currently **%s**.", deviceLabel(d), onlineWord(current))
					log.Println(msg)
					// if err := sendDiscord(ctx, cfg.DiscordWebhook, msg); err != nil {
					// 	log.Printf("discord error: %v", err)
					// }
				} else if prev != current {
					state := "ONLINE"
					if !current {
						state = "OFFLINE"
					}
					msg := fmt.Sprintf(":electric_plug: %s is now **%s**", deviceLabel(d), state)
					if err := sendDiscord(ctx, cfg.DiscordWebhook, msg); err != nil {
						log.Printf("discord error: %v", err)
					} else {
						log.Printf("notified: %s -> %s", deviceLabel(d), state)
					}
				}
				last[d.ID] = current
			}
		}
	}
}

func onlineWord(b bool) string {
	if b {
		return "ONLINE"
	}
	return "OFFLINE"
}
