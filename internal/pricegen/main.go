// Command pricegen writes the price table of agentkit from the LiteLLM model
// list: the models of the providers the three harnesses run on, with the
// prices of reading and writing the cache.
//
//	go run ./internal/pricegen -out price_gen.go [-src URL|file]
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"go/format"
	"io"
	"maps"
	"math"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const defaultSrc = "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json"

// providers are the LiteLLM providers whose models the harnesses run: Claude
// Code on Anthropic, Codex on OpenAI, opencode on either and on DeepSeek.
var providers = []string{"anthropic", "deepseek", "openai"}

// modes are the LiteLLM modes of a model that answers a conversation; images,
// speech and embeddings are priced per other units.
var modes = []string{"chat", "responses"}

func main() {
	src := flag.String("src", defaultSrc, "LiteLLM model list: a URL or a file")
	out := flag.String("out", "price_gen.go", "the Go file to write")
	flag.Parse()

	if err := run(*src, *out); err != nil {
		fmt.Fprintln(os.Stderr, "pricegen:", err)
		os.Exit(1)
	}
}

func run(src, out string) error {
	data, err := load(src)
	if err != nil {
		return err
	}
	prices, err := table(data)
	if err != nil {
		return err
	}
	code, err := render(prices)
	if err != nil {
		return err
	}

	return os.WriteFile(out, code, 0o644) //nolint:gosec // a source file of the module, readable by all
}

func load(src string) ([]byte, error) {
	if !strings.HasPrefix(src, "https://") && !strings.HasPrefix(src, "http://") {
		return os.ReadFile(src)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("get %s: %s", src, resp.Status)
	}

	return io.ReadAll(resp.Body)
}

// price is a row of the table, USD per million tokens.
type price struct {
	rates
	LongAbove int
	Long      rates
}

type rates struct {
	Input, CachedInput, CacheWrite, CacheWrite1h, Output float64
}

// entry is the part of a LiteLLM model this table needs; the costs are per
// token. A long tier repeats the fields with a suffix — "_above_272k_tokens".
type entry map[string]json.RawMessage

func (e entry) cost(field string) (float64, bool) {
	raw, ok := e[field]
	if !ok {
		return 0, false
	}
	var v float64
	if json.Unmarshal(raw, &v) != nil {
		return 0, false
	}

	return v, true
}

func (e entry) text(field string) string {
	var v string
	_ = json.Unmarshal(e[field], &v) // not a string: empty

	return v
}

// tiers are the long-prompt tiers LiteLLM writes, by the suffix of their
// fields: the whole request pays the tier when its prompt is over the size.
var tiers = []struct {
	suffix string
	above  int
}{
	{"_above_100k_tokens", 100_000},
	{"_above_272k_tokens", 272_000},
}

// rates reads the prices of a request with the field suffix: "" for the
// base, a tier's otherwise. False when the input or output price is missing.
//
//   - Without a cache-read price there is no discount for the cache. Without
//     a cache-write price, or with a zero one, written tokens are billed as
//     input: that is how OpenAI and DeepSeek bill them, and LiteLLM writes it
//     both ways. Without an hour's write price there is no hour's cache.
//   - A tier without a cache price scales the base one by the tier's input.
func (e entry) rates(suffix string, base *rates) (rates, bool) {
	in, okIn := e.cost("input_cost_per_token" + suffix)
	out, okOut := e.cost("output_cost_per_token" + suffix)
	if !okIn || !okOut {
		return rates{}, false
	}
	r := rates{Input: perMillion(in), Output: perMillion(out)}
	scale := func(v float64) float64 { return v }
	if base != nil && base.Input > 0 {
		scale = func(v float64) float64 { return math.Round(v*r.Input/base.Input*1e6) / 1e6 }
	}

	r.CachedInput, r.CacheWrite = r.Input, r.Input
	if base != nil {
		r.CachedInput, r.CacheWrite, r.CacheWrite1h = scale(base.CachedInput), scale(base.CacheWrite), scale(base.CacheWrite1h)
	}
	if v, ok := e.cost("cache_read_input_token_cost" + suffix); ok {
		r.CachedInput = perMillion(v)
	}
	if v, ok := e.cost("cache_creation_input_token_cost" + suffix); ok && v > 0 {
		r.CacheWrite = perMillion(v)
	}
	if v, ok := e.cost("cache_creation_input_token_cost_above_1hr" + suffix); ok && v > 0 {
		r.CacheWrite1h = perMillion(v)
	}

	return r, true
}

// dated is a model id with a snapshot date: agentkit.PriceOf finds it by the
// id without the date when the table has only that.
var dated = regexp.MustCompile(`^(.+)-(?:\d{8}|\d{4}-\d{2}-\d{2})$`)

// table picks the models of providers in a LiteLLM list and prices them per
// million tokens.
//
//   - The prices of a request: see entry.rates.
//   - An id under a provider prefix ("deepseek/deepseek-chat") goes in without
//     it, unless the bare id has its own entry.
//   - A dated id that costs what its undated id costs is left out.
//   - Batch, priority, flex and the 12-hour cache of OpenAI are not modelled:
//     the harnesses run none of them by default.
func table(data []byte) (map[string]price, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("decode the model list: %w", err)
	}

	prefixed := map[string]price{}
	out := map[string]price{}
	for id, msg := range raw {
		var e entry
		if json.Unmarshal(msg, &e) != nil {
			continue
		}
		provider := e.text("litellm_provider")
		if !slices.Contains(providers, provider) || !slices.Contains(modes, e.text("mode")) {
			continue
		}
		base, ok := e.rates("", nil)
		if !ok {
			continue
		}
		p := price{rates: base}
		for _, t := range tiers {
			if long, ok := e.rates(t.suffix, &base); ok {
				p.LongAbove, p.Long = t.above, long

				break
			}
		}

		if bare, ok := strings.CutPrefix(id, provider+"/"); ok {
			prefixed[bare] = p

			continue
		}
		if strings.ContainsAny(id, "/:") { // other routes, fine-tunes
			continue
		}
		out[id] = p
	}
	for id, p := range prefixed {
		if _, ok := out[id]; !ok && !strings.Contains(id, "/") {
			out[id] = p
		}
	}
	for id, p := range out {
		if m := dated.FindStringSubmatch(id); m != nil {
			if base, ok := out[m[1]]; ok && base == p {
				delete(out, id)
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no models of %s in the list", strings.Join(providers, ", "))
	}

	return out, nil
}

// perMillion turns a cost per token into a cost per million tokens, rounded to
// a millionth of a dollar: 1e-7 per token is 0.09999999999999999 per million in
// floating point.
func perMillion(v float64) float64 {
	return math.Round(v*1e12) / 1e6
}

func render(prices map[string]price) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("// Code generated by internal/pricegen; DO NOT EDIT.\n\n")
	b.WriteString("package agentkit\n\n")
	fmt.Fprintf(&b, "// generatedPrices are the LiteLLM prices of %s models, USD per million\n", strings.Join(providers, ", "))
	fmt.Fprintf(&b, "// tokens. Source: %s.\n", defaultSrc)
	b.WriteString("var generatedPrices = map[string]Price{\n")

	for _, id := range slices.Sorted(maps.Keys(prices)) {
		p := prices[id]
		fmt.Fprintf(&b, "\t%q: {%s", id, p.rates.fields())
		if p.LongAbove > 0 {
			fmt.Fprintf(&b, ", LongAbove: %d, Long: Rates{%s}", p.LongAbove, p.Long.fields())
		}
		b.WriteString("},\n")
	}
	b.WriteString("}\n")

	return format.Source(b.Bytes())
}

// fields are the four prices every row has, and the hour's write where
// there is one: most models have none.
func (r rates) fields() string {
	f := fmt.Sprintf("Input: %s, CachedInput: %s, CacheWrite: %s, Output: %s", num(r.Input), num(r.CachedInput), num(r.CacheWrite), num(r.Output))
	if r.CacheWrite1h > 0 {
		f += ", CacheWrite1h: " + num(r.CacheWrite1h)
	}

	return f
}

func num(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}
