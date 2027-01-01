// Command plugin-mak is the Grodt plugin mak: Hungarian government securities (Magyar Állampapír), which values MÁK
// bonds by their own terms.
package main

import "github.com/grodt-app/grodt/sdk"

func main() {
	sdk.Serve(register)
}

// register registers the plugin's handlers: the manifest's jobs, views, actions and the kind's valuation.
func register(p *sdk.Plugin) {
	p.Job("catalog", catalogJob)
	p.Job("coupons", couponsJob)
	p.View("catalog", func(c *sdk.Call, req sdk.ViewRequest) (sdk.View, error) {
		return catalogView(callStore{c}, req)
	})
	p.View("series", func(c *sdk.Call, req sdk.ViewRequest) (sdk.View, error) {
		return seriesView(callStore{c}, callLedger{c}, req)
	})
	p.Action("buy", func(c *sdk.Call, req sdk.ActionRequest) (sdk.ActionResult, error) {
		return buy(callStore{c}, callLedger{c}, req)
	})
	p.View("sales", func(c *sdk.Call, req sdk.ViewRequest) (sdk.View, error) {
		return salesView(callStore{c}, callLedger{c}, req)
	})
	p.View("sell", func(c *sdk.Call, req sdk.ViewRequest) (sdk.View, error) {
		return sellView(callStore{c}, callLedger{c}, req)
	})
	p.Action("sell", func(c *sdk.Call, req sdk.ActionRequest) (sdk.ActionResult, error) {
		return sell(callStore{c}, callLedger{c}, req)
	})
	p.View("prices", func(c *sdk.Call, req sdk.ViewRequest) (sdk.View, error) {
		return pricesView(callStore{c}, callLedger{c}, req)
	})
	p.Action("price-save", func(c *sdk.Call, req sdk.ActionRequest) (sdk.ActionResult, error) {
		return savePrice(callStore{c}, callLedger{c}, req)
	})
	p.Action("price-delete", func(c *sdk.Call, req sdk.ActionRequest) (sdk.ActionResult, error) {
		return deletePrice(callStore{c}, req)
	})
	p.View(panelView, func(c *sdk.Call, req sdk.ViewRequest) (sdk.View, error) {
		return holdingPanel(callStore{c}, callLedger{c}, req)
	})
	p.InstrumentKind(bondKind, func(c *sdk.Call, req sdk.ValuationRequest) (sdk.ValuationResult, error) {
		return value(callStore{c}, req)
	})
}
