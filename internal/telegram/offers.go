package telegram

import (
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
)

var offerScripts = regexp.MustCompile(`(?is)<script\b[^>]*\btype\s*=\s*["']application/ld\+json["'][^>]*>(.*?)</script\s*>`)
var hiddenHTML = regexp.MustCompile(`(?is)<script\b[^>]*>.*?</script\s*>|<style\b[^>]*>.*?</style\s*>`)

// Prefer explicit availability and ruble prices from offers to unrelated
// prices in the navigation, footer, or recommendations.
func structuredOffers(raw string) (prices []int, stock *bool) {
	var available, known bool
	var visit func(any, int)
	visit = func(value any, depth int) {
		if depth > 16 || len(prices) >= 80 {
			return
		}
		switch obj := value.(type) {
		case []any:
			for _, v := range obj {
				visit(v, depth+1)
			}
		case map[string]any:
			for _, key := range []string{"@graph", "offers", "mainEntity", "itemListElement", "item"} {
				if v, ok := obj[key]; ok {
					visit(v, depth+1)
				}
			}
			typ, _ := obj["@type"].(string)
			if typ != "Offer" && typ != "AggregateOffer" {
				return
			}
			state, _ := obj["availability"].(string)
			state = state[strings.LastIndex(state, "/")+1:]
			switch state {
			case "SoldOut", "OutOfStock", "Discontinued":
				known = true
				return
			case "InStock", "LimitedAvailability", "OnlineOnly":
				known = true
				available = true
			}
			currency, _ := obj["priceCurrency"].(string)
			if !strings.EqualFold(currency, "RUB") && currency != "₽" {
				return
			}
			for _, key := range []string{"lowPrice", "price"} {
				var amount float64
				switch v := obj[key].(type) {
				case float64:
					amount = v
				case string:
					s := strings.Join(strings.Fields(v), "")
					amount, _ = strconv.ParseFloat(strings.ReplaceAll(s, ",", "."), 64)
				}
				if amount > 0 && amount <= 500000 {
					prices = append(prices, int(math.Ceil(amount)))
					return
				}
			}
		}
	}
	for _, part := range offerScripts.FindAllStringSubmatch(raw, 32) {
		var value any
		if len(part[1]) <= 512<<10 && json.Unmarshal([]byte(part[1]), &value) == nil {
			visit(value, 0)
		}
	}
	if known {
		stock = &available
	}
	return
}
