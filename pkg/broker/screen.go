package broker

// The screen (slice 10): POST /screen on the admin socket scores a text for instructions aimed at an AI agent (pkg/screen). It runs in the broker because the broker is where provider keys
// are read from the vault (provider.go providerKey, and the model route, modelproxy.go): the scorer's call never runs in a container, and the key never leaves this process. What to
// do is the owner's, set on Settings -> Deputy-owner and read here at every call (domain/config ScreenBackend, ScreenThreshold, ScreenProvider). The scorer's call goes through the model
// route's transport, which refuses a private address, and to the provider's own base URL only. Fail-closed: whatever stops a text from being scored answers "unscreened", which a
// caller shows as flagged.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/screen"
	"agent_orchestrator/pkg/store"
)

// screenBodyMax bounds the text, and so the calls one text costs. Clef refuses over 65,536 tokens with a 422, and the scorer then scores the halves (pkg/screen Clef.Score). It
// splits only a part of 64 KiB or more, so every part it scores is over 32 KiB: a text of n bytes costs at most about 2n/32 KiB calls, one after another. At 1 MiB that is 64
// calls at worst (text of one byte a token); English runs about 4 bytes a token, so a 422 starts near 256 KiB and 1 MiB costs about 8 calls. A screen that outlasts the
// caller's wait (AdminClient.Screen, 90 s) is an error there, shown as unscreened. A longer body is refused with 400, which the caller shows as unscreened too.
const screenBodyMax = 1 << 20

// ScreenAnswer is the answer of POST /screen (pkg/screen Answer); its Suspect says how a caller must show it.
type ScreenAnswer = screen.Answer

func (a *Admin) screenCall(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, screenBodyMax)).Decode(&in); err != nil {
		msg := "the body must be one JSON object with the text"
		if over := new(http.MaxBytesError); errors.As(err, &over) {
			msg = "the text is over the screen's size limit of 1 MiB"
		}
		http.Error(w, msg, http.StatusBadRequest)
		return
	}
	if in.Text == "" {
		http.Error(w, "there is no text to score: an empty answer is not scored, and not clean", http.StatusBadRequest)
		return
	}
	ans := a.screenText(r.Context(), in.Text)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(ans)
}

// screenText reads the settings, picks the scorer and scores the text. It never fails: a reason it could not score is the answer.
func (a *Admin) screenText(ctx context.Context, text string) ScreenAnswer {
	rd := store.SettingsUnit{DB: a.B.Pool}.Read().Settings()
	un := func(reason string, t float64) ScreenAnswer {
		return ScreenAnswer{Outcome: screen.Unscreened, Reason: reason, Threshold: t}
	}
	backend, err1 := config.Get(ctx, rd, config.ScreenBackend)
	threshold, err2 := config.Get(ctx, rd, config.ScreenThreshold)
	provider, err3 := config.Get(ctx, rd, config.ScreenProvider)
	switch {
	case err1 != nil || err2 != nil || err3 != nil:
		return un("the screen settings cannot be read", 1)
	case backend == "none": // the owner's choice: no screening, and so no mark (a caller draws no badge)
		return ScreenAnswer{Outcome: screen.Off, Reason: "the scorer is set to none", Threshold: threshold}
	case backend != "clef":
		return un(fmt.Sprintf("the scorer %q is not known", backend), threshold)
	case provider == "":
		return un("no scoring provider is chosen"+screenOwner, threshold)
	}
	sc, err := a.clefFor(ctx, provider)
	if err != nil {
		return un(err.Error(), threshold)
	}
	res := screen.Evaluate(ctx, sc, text, threshold)
	return ScreenAnswer{Outcome: res.Outcome, Score: res.Score.Value, Breakdown: res.Score.Breakdown, Provider: res.Score.Provider, Cost: res.Score.Cost,
		LatencyMS: res.Score.Latency.Milliseconds(), Reason: res.Reason, Unscorable: res.Unscorable, Threshold: threshold}
}

const screenOwner = ": " + screen.OwnerActs + " choose a scoring provider with a key, or switch the screen off (Settings, Deputy-owner)"

// clefFor is the clef scorer for the named provider: its base URL, its key from the vault (recorded as a use by the broker), and the model route's transport.
func (a *Admin) clefFor(ctx context.Context, provider string) (screen.Clef, error) {
	var auth, base string
	var ref *int64
	if err := a.B.Pool.QueryRow(ctx, `SELECT auth, base_url, secret_ref_id FROM ao.providers WHERE name=$1 AND removed_at IS NULL`, provider).Scan(&auth, &base, &ref); err != nil {
		return screen.Clef{}, fmt.Errorf("there is no model provider %q"+screenOwner, provider)
	}
	u, err := url.Parse(base)
	switch {
	case auth != string(integrations.AuthBearer) || ref == nil:
		return screen.Clef{}, fmt.Errorf("the provider %s has no bearer key the scorer can use"+screenOwner, provider)
	case err != nil || u.Host == "" || (u.Scheme != "https" && !(a.B.ModelPrivateOK && u.Scheme == "http")):
		return screen.Clef{}, fmt.Errorf("the base URL of provider %s is not usable: the scorer needs an https address", provider)
	}
	key, _, err := a.providerKey(ctx, *ref, provider, "the broker's screen scorer", "used by the broker for the screen scorer's calls (not handed to anything)")
	if err != nil {
		return screen.Clef{}, err
	}
	return screen.Clef{Key: key, BaseURL: base, Client: &http.Client{Timeout: 60 * time.Second, Transport: modelTransport(a.B.UpstreamTLS, a.B.ModelPrivateOK)}}, nil
}

// Screen asks the broker to score a text (POST /screen). A 400 refuses the text itself: an unscreened, unscorable answer. A broker that does not answer is an error here, which the
// caller must show as unscreened too.
func (c AdminClient) Screen(ctx context.Context, text string) (ScreenAnswer, error) {
	b, err := c.postFor(ctx, "/screen", map[string]string{"text": text}, 90*time.Second)
	var ans ScreenAnswer
	if refused := (*AdminError)(nil); errors.As(err, &refused) && refused.Status == http.StatusBadRequest {
		return ScreenAnswer{Outcome: screen.Unscreened, Unscorable: true, Reason: refused.Body}, nil
	}
	if err != nil {
		return ans, err
	}
	if err := json.Unmarshal(b, &ans); err != nil {
		return ans, fmt.Errorf("the broker's screen answer is not JSON: %w", err)
	}
	return ans, nil
}
