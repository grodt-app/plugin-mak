# plugin-mak

Grodt's plugin for Hungarian government securities (MÁK): it adds a bond instrument kind valued by the bond's own terms. So far it keeps MÁK's catalogue and the coupon schedules of FixMÁP and MÁP Plusz from ÁKK, shows the catalogue in Add transaction, buys a series from it with MÁK's quote or the figures of the user's MÁK statement, sells one back from its Holding panel or from Add transaction, keeps each user's own prices of a series, posts coupons, MÁP Plusz reinvestments and redemptions by itself, values every bond holding on any date, and shows a holding's buy-back amount, terms and coupon schedule on its Holding screen.

## Install

1. Download `mak-vX.Y.Z.tar.gz` from the repository's release.
2. Unpack it into Grodt's plugin folder (`/plugins` in the container, `PLUGINS_DIR` otherwise):
   `tar -C /path/to/plugins -xzf mak-vX.Y.Z.tar.gz`. This gives `plugins/mak/manifest.json` and
   `plugins/mak/bin/<os>-<arch>`.
3. Within a few seconds the plugin shows on the Plugins page. An admin enables it once, for the whole installation.

To update, replace the folder with the new release's. To remove, delete the folder.

An update whose manifest asks for more than the one a user enabled asks that user to confirm it once, on the Plugins
page; until they do, their calls to the plugin are refused: its views and actions answer
`plugin_unavailable`, their bond holdings are unvalued and their figures partial, and their `coupons` job waits. The
update that adds the owner collection `manual-prices` is such an update: each user who enabled MÁK confirms
it once.

## What it does

- **The `catalog` job** (a system job, daily at 06:00 Budapest time, and on "Run now" on the Data and jobs page) fetches
  both of allampapir.hu's unofficial feeds and stores them in the plugin's shared collections:
  - the **price feed** (`POST /api/networkRate/get_prices`, `{"paper": G}` for the groups `MAP`, `MAPP`, `EMAP`, `DKJ`
    and `BABA`): a snapshot of every series with MÁK's sale and buy-back prices and accrued interest, as % of par, for
    one **settle date**, which can be the next business day. `1MAP` is not fetched: the site answers it 404, as no
    1MÁP series is outstanding (2026-11-22).
  - the **rate feed** (`POST /api/retailInterest/get_all_data`, `{}`): every series' whole history of announced rates,
    about 1,600 records back to 2000, on every call.
  - Since 2026 both need a CSRF token: `GET /api/csrf` sets the cookie `csrf_cookie_name` and answers the token, which
    each POST sends back in `X-CSRF-TOKEN` beside the cookie. A POST answered `403 csrf_failed` fetches a new token
    once, as the site's own script does. The User-Agent is `grodt-plugin-mak/1`. The manifest's provider
    `allampapir` allows 30 requests a minute and 500 a day; a run makes 7.
  - Then, from **ÁKK's public data API** (ÁKK is Hungary's government debt management agency), the **cash flow** of
    each FixMÁP and MÁP Plusz series (the price feed's `MÁP Plusz` and `MÁPP_T`) that has no schedule stored:
    `GET https://www.akk.hu/api/data/xpose3-dwh/data?query=getCashflow&longName=<code>`, one request per series, no
    token. A schedule is fetched once; a series is asked again only while none is stored. The manifest's provider
    `akk` allows 60 requests a minute and 1,000 a day: the first run asks for the 175 series of the catalogue (2026-11-22)
    in about three calls, a minute apart, and a later run only for series new to the catalogue.
  - Last, the **accrual check**: for every supported series the catalogue lists with MÁK's price
    on the settle date, the plugin's own accrued interest for that day, rounded to MÁK's 4 decimals, against the price
    feed's `accruedInterest`. The run's summary says how many agree, and names each that differs, with both figures,
    and each that could not be checked, with why: the first five of each, and how many more.
- **What it stores** (all shared: every user reads them, only the job writes them; numbers are exact decimals, as MÁK
  publishes them, rates in % a year and prices in % of par; ÁKK's coupon amounts are per unit of face, 0.0175 for
  1.75 %):

  | Collection | Key | Indexed | A document |
  |---|---|---|---|
  | `series` | the series code, `A291025Q26` | `seen`, `name`, `type`, `maturity` | the series' name, type, currency, issue and maturity dates, the price feed's coupon as last given, `seen` (the newest settle date that listed it), that day's price, and the rate the catalogue shows |
  | `prices` | `<code>@<settle date>` | `code`, `date` | one snapshot's bid, ask, accrued interest and coupon |
  | `rates` | `<name>@<validFrom>`, `2032/J@2026-04-22` | `name`, `validFrom`, `type` | one record of the rate feed: from, to (both included), the rate (or, for MÁP Plusz, its range), as sent and read |
  | `terms` | the series code, `A270722Q24` | `name`, `type`, `maturity` | a FixMÁP or MÁP Plusz series' coupon schedule from ÁKK: its name, type, ISIN, issue date and redemption, and its periods, each with its start, end, annual rate and ÁKK's amount per unit of face, as ÁKK gives them (a document stored before then may also hold the offering's amount as `offeringPaid`, and `disagrees`; both are left unread) |

  Each user's purchases and manual prices are in owner collections (only that user's calls read and write them):

  | Collection | Key | Indexed | A document |
  |---|---|---|---|
  | `purchases` | the batch key of the buy it details, `buy/<code>/<flow key>` (a lot's `Key`) | `code`, `date` | what the buy does not hold: the face, the clean price and the accrued interest in % of par, the amount paid, and where each came from (`source` `quote` or `statement`; `price` `mak`, `manual` (the user's own price of the day), `estimated`, `statement` or `derived`; `accruedFrom` `mak`, `computed` or `statement`), with the dates of the prices it used |
  | `manual-prices` | `<code>@<date>`, `A270722Q24@2026-11-24` | `code`, `date` | `{v, code, date, ask, bid}`: the user's own sale price (`ask`) and buy-back price (`bid`) of the series on the day, in % of par to at most 4 decimals, `null` for one not given; at least one is |

- **Its rules:** it fetches both feeds before it stores anything, so a fetch that fails, or a feed with nothing in it,
  fails the run with its reason and leaves yesterday's data. It never deletes: a series, price or rate record a feed
  leaves out stays, and a field a feed leaves out keeps its stored value. A field the
  feed gives replaces the stored one, so a corrected rate replaces the old one. A rate period that has ended is
  final: the feed can no longer change its end or its rate (in December 2026 MÁK started publishing each
  series' first period merged with the next, with the next one's rate; a merged record ending a whole coupon period
  later gives that next period back, unless the feed publishes that period itself). The plugin also carries the rate
  periods of PMÁP, BMÁP, EMÁP and PEMÁP that had ended by 2026-11-22, and 2036/I1's first period, still running
  then, as the rate feed published them (`baseline-rates.json`), and stores each one it has not stored yet, so that
  a new install knows the first periods MÁK's feed no longer gives. A first period that ends after that
  date is as MÁK publishes it, unless it is merged: its next period is recovered and it is kept as stored. It
  writes only what changed, so a repeated run writes nothing; its summary says how many series, prices and rate
  periods it stored. Prices go under
  the record's settle date, else the snapshot's (the DKJ group's is empty), never under the day of the run. An ÁKK
  call that fails, or an answer that cannot be read in full, fails only that series' schedule: the summary names it
  with why, and the next run asks again. After three failed calls in a row, the run leaves the rest for the next one.
  A series ÁKK does not know (an empty answer) has no schedule, never one of no coupons.
- **Coupon periods**: the source's own periods are the truth, and the
  plugin computes no grid. For PMÁP, BMÁP, EMÁP and PEMÁP the source is MÁK's rate feed; for FixMÁP and MÁP Plusz it
  is ÁKK's cash flow, whose dates and rates matched the offering documents (Ismertető) of all 175 series. A period is
  `[start, end)`: from the issue date or the coupon before, included, to its coupon date, not included, as the
  offerings say. The coupon date is stored as ÁKK gives it, not rolled: the payment is on the next business day, with
  no interest for the days it moves, and the code that pays or accrues a coupon rolls it. ÁKK's rows are sorted by
  date (N2027/35's come out of order), and its numbers are read from their JSON text, never through a float.
- **Where ÁKK and the offering disagree:** in 13 old MÁP Plusz N-series, ÁKK's amount for a first-year half-year
  coupon differs from the offering's, which is the annual rate ÷ 2 (1.75 % and 2.00 %); ÁKK's look counted by days.
  N2028/01, for example: 1.74 % and 2.02 % in ÁKK, 1.75 % and 2.00 % in the offering. The stored schedule keeps
  ÁKK's figures only; the offering's are the table `offering` in `terms.go`, applied each time a schedule is read
  (`Terms.amounts`), so a corrected table reaches every posted coupon and value on the next run. Until the
  owner's MÁK statement says which was paid, the offering's is used. The 13, with ÁKK's amount → the
  offering's, in % of face:

  | Series | Code | Coupon date: ÁKK → offering |
  |---|---|---|
  | N2026/50 | N261213 | 2022-12-13: 2.01 → 2.00 |
  | N2026/52 | N261227 | 2022-12-27: 2.01 → 2.00 |
  | N2027/01 | N270103 | 2022-07-03: 1.74 → 1.75; 2023-01-03: 2.02 → 2.00 |
  | N2027/02 | N270110 | 2022-07-10: 1.74 → 1.75; 2023-01-10: 2.02 → 2.00 |
  | N2027/18 | N270502 | 2022-11-02: 1.76 → 1.75; 2023-05-02: 1.98 → 2.00; 2024-05-02: 4.51 → 4.50 |
  | N2027/34 | N270822 | 2023-02-22: 1.76 → 1.75; 2023-08-22: 1.98 → 2.00 |
  | N2027/43 | N271024 | 2023-10-24: 2.01 → 2.00 |
  | N2027/52 | N271227 | 2023-12-27: 2.01 → 2.00 |
  | N2028/01 | N280102 | 2023-07-02: 1.74 → 1.75; 2024-01-02: 2.02 → 2.00 |
  | N2028/18 | N280502 | 2023-11-02: 1.76 → 1.75; 2024-05-02: 1.99 → 2.00 |
  | N2028/34 | N280821 | 2024-02-21: 1.76 → 1.75 |
  | N2029/01 | N290102 | 2024-07-02: 1.74 → 1.75; 2025-01-02: 2.01 → 2.00 |
  | N2029/19 | N290506 | 2024-11-06: 1.76 → 1.75 |
- **Types:** FixMÁP, PMÁP, BMÁP, EMÁP, PEMÁP, MÁP Plusz (the price feed's `MÁP Plusz` and `MÁPP_T`) and DKJ are
  supported. Anything else, such as Babakötvény (`BABA`) and the wholesale `KTV`, is kept and listed as "not
  supported yet".
- **What the rate feed's records are** differs by type (checked 2026-11-22): PMÁP, BMÁP, EMÁP and PEMÁP have one per
  coupon period, the first starting one to a few days before the issue date; FixMÁP and MÁP Plusz have one per series,
  its sale window and rate (for MÁP Plusz a range such as `6,25 - 7,25 %`), not its coupon periods; DKJ has none.
- **Add transaction** has two entries (`transactionEntries` in `manifest.json`); the core calls each one's first view
  with `accountId`, the account Add transaction was opened from, and `portfolioId` when it was opened for a portfolio.
  - **Government bond** (`government-bond`, the view `catalog`) lists the series of the newest settle date by type, on
    sale or not, each with its maturity, current rate and price, and searches them live by series code, name or type,
    without regard to accents. A series not supported yet is listed and opens nothing. A supported one opens its buy
    form (below).
  - **Government bond sale** (`bond-sale`, the view `sales`; `sales.go`) lists the series the account holds
    today, in that portfolio or, without one, in all of them, by maturity: each with the face held and, under it, its
    buy-back amount today, as the Holding panel works it out (below), marked when estimated or at the user's own
    price, or why there is none (such as "MÁK buys none back"). Each opens the sale form, the view `sell` (below),
    with the series, its instrument, the account and the portfolio. A series the catalogue does not have is listed by
    its code and opens nothing. With none held, a line says so.
- **Buying a series**: a supported series opens its buy form: the face amount first, then the price: MÁK's
  quote, or the user's MÁK statement, with the statement's two fields when it is, then the quote's figures live as
  the user types, then the purchase date, starting on today (empty before the issue date, from maturity on, or
  without a time zone), portfolio, account and a switch "Use the account's cash", off at first (paid from outside
  Grodt), and Add buy.
  - **MÁK's quote**, worked out live as the user types. Its clean price is the day's sale price by the plugin's one
    price rule (below): the user's own price of the day, else MÁK's sale price of the day when the price feed
    published one; otherwise it is interpolated by days between the sale prices on both sides of the day, the user's
    or MÁK's, and marked estimated. A day MÁK did not sell the series
    (only a buy-back price), or without a sale price on both sides, has no quote: a sale price is never taken from one
    side alone. Its accrued interest is always of the same day: MÁK's figure when it published a price that day,
    else the plugin's, computed from the series' periods. The total is face × (clean + accrued) ÷ 100, rounded half
    away from zero to whole forints or euro cents.
  - **The statement's figures**: the clean price, the total, or both. A total is the buy's amount exactly as typed;
    with it alone, the clean price is the total less the day's accrued interest; with the clean price alone, the total
    is worked out as for a quote; with both, the accrued interest is what the total holds beyond the clean price. A
    total less than the face amount at the clean price is an error beside it, with the least total as a money value
    inside the form, under the price, never in the error's words.
  - **Adding it** creates the series' instrument of the kind `hu-gov-bond` (the series code as its symbol, its
    currency, no exchange) when there is none, then commits one batch: the buy (quantity the face, in units of 1 Ft or
    1 EUR, a DKJ in multiples of 10,000 Ft; price the clean price per unit of face, 99.852 % as 0.99852, to 8
    decimals; amount the cash paid; settlement as chosen) and its document in `purchases`, under the buy's own batch
    key. The keys are made from the flow key, so a double click buys once and two flows buy twice. Once the buy is
    written, the `coupons` job is enqueued (`Call.Jobs().Enqueue`), so its coupons follow it at once; an enqueue that
    fails leaves the buy as it is, and the daily run catches up.
  - The quote's dates (the purchase date, the two days an estimate is from, the first day of the period the accrued
    interest runs in) are rows' values, and the form's errors name none: the series' terms over the form give its
    issue date and maturity. So is the rate a year the computed accrued interest runs at, a ratio value beside the
    period's first day.
- **Selling back** (`sell.go`): the Holding panel's buy-back section has
  a Sell button, while the screen's scope holds face today and the series has not matured, which opens the view
  `sell` (parameters `series`, `instrumentId`, and the screen's `accountId` and `portfolioId`) in the panel's frame:
  a live sale form with the quote inside it, under the price, as the user types. Add transaction's "Government bond
  sale" opens it too, for the account and portfolio it was opened for.
  - **The form:** the face amount first; then the price: MÁK's quote, or "My statement", with the buy-back price on
    the statement (% of par), the total received, or both; then the quote's figures, including the face the chosen
    account and portfolio hold at the end of the sale date; then the sale date, starting on today, the portfolio and
    account, starting on the position of the scope that holds the most face today, and a switch "Keep the money in
    the account", off at first (paid into outside Grodt); and Add sale. Over it: the series' issue date, the first
    day MÁK buys none back and the redemption date.
  - **MÁK's quote** is the Treasury's (Magyar Államkincstár): the day's buy-back price by the price rule below (a euro series at the next
    business day's price, MÁP Plusz at 100 % in its par window, the user's own price first, an estimate between two
    days or from one within 5 days marked so), plus the accrued interest of the sale's day (MÁK's figure, else the
    plugin's); the total is face × (buy-back price + accrued interest) ÷ 100, rounded half away from zero to whole
    forints or euro cents (1,001 Ft at 99.123 with 0.456 is 997 Ft). From the day after a coupon's record date (E-2) to
    its payment the accrued interest is 0, whatever MÁK's figure, even on the weekend days of a coupon date on a
    Saturday, which are in the next period already; the quote says that the coupon, with its payment date, stays the
    seller's: the coupons job still posts it to them. The statement's price or total alone takes the same 0. In the par window it says so, with the window's last day.
  - **The statement's figures** are taken as a purchase's: the total alone is the amount exactly, the buy-back price
    being the total less the day's accrued interest; the price alone gives the total as for a quote; both give the
    accrued interest as what the total holds beyond the price.
  - **Checks**, each an error beside its field: the date from the issue date, before the rolled maturity, not after
    today, and, with MÁK's quote, not in the last 2 business days before maturity, when MÁK buys none back (from the
    statement such a sale is taken); the face a positive multiple of a unit (10,000 Ft for a DKJ) and not more than
    the account and portfolio hold at the end of the date (`Call.Positions`), whose face held the form shows as a
    money value inside the form, under the price, never in the error's words; a total from the statement less than the
    face amount at the buy-back price, with the least total shown so; a day without a
    quote asks for the statement's figures. The core's quantity guard still checks every later date; its refusal
    is shown as a message.
  - **Sell** commits one batch with one `createTransaction` under `sell/<series code>/<flow key>`: a `sell` of the
    face (quantity), at the buy-back price per unit of face (99 % as 0.99, to 8 decimals), its amount the total
    received, which Grodt takes as given for the kind, settled as chosen, in the instrument the position names.
    Grodt closes the oldest lots first and computes the realised gain; the plugin stores no document for a sale and
    creates no instrument. A double click sells once, two flows twice; a sale the owner deleted, and a key used for
    other figures, each have their message, any other refusal is "Not sold: <reason>", and success answers `close`,
    which returns the panel to its first view and refreshes the Holding screen. Then the `coupons` job is enqueued,
    as after a buy.
- **A series' price on a day** (`priceOn` in `price.go`): one rule gives
  a series' sale price and its buy-back price for a day, with where each comes from. The purchase quote, the sale's
  quote and the Holding panel's buy-back amount all take it. In this order:
  1. In the last 2 business days before the series' rolled maturity there is no buy-back price: MÁK buys none back,
     and redeems it at par. A manual price does not change this.
  2. The user's own **manual price** of the day (below), on that side: of that day only (rule 16). For a euro series'
     buy-back price, a manual price of another day settled on the same business day is not the day's price: it is
     an estimate, the nearest there is, after MÁK's published price for the settle date.
  3. For MÁP Plusz, a buy-back price in its **par window** is 100 %, whatever the price feed holds: the 5 business
     days after each coupon's payment day (its coupon date rolled to a business day), not counting the day itself
     nor a decree working Saturday. The last coupon, paid with the redemption, has none.
  4. MÁK's published price for the settle date: the day itself, or, for a euro series' (EMÁP, PEMÁP) buy-back price,
     the next business day, as the Treasury settles it. A sale price is kept to 6 decimals of a percent, a buy-back
     price to the feed's 4.
  5. Else interpolated by days between the prices on both sides of the settle date, the nearest stored on each side,
     MÁK's or the user's, the user's when as near; never across a par window's edge: a price in a window, or past
     one, is not an end. A manual price stands at its own day's settle date, so that a euro series' buy-back price
     of a day stands where MÁK's price for the next business day does. Estimated.
  6. Else, for a buy-back price only, the nearest of them within 5 days on one side, within the same bounds.
     Estimated.
  7. Else none, with why.

  The user's prices are read only in their own calls, so another user never gets them, and the value never reads
  them.
- **Manual prices** (`manual.go`): a user enters a series' sale price, buy-back
  price or both, for a day, for themselves, such as their bank's price or one for a day MÁK published none. Each is
  in % of par, more than 0 and less than 200, to at most 4 decimals; the day is from the issue date, before maturity
  and not after the user's today. They are kept in the owner collection `manual-prices`, one document per series and
  day, never in the shared catalogue. In that user's quotes (a purchase, a sale and the Holding panel's buy-back
  amount) a manual price is its day's price, before MÁK's, and an end of an estimate, marked as the user's. It never
  enters a value, which stays pulled to par; the accrued interest is never entered.
  - **The view `prices`** (parameter `series`) lists the user's prices of the series, newest first, each day with its
    sale price and its buy-back price, and has a form to enter one: the day, the sale price and the buy-back price.
    Each row opens its own form (the parameter `date`), with Save and Delete. **The actions** `price-save` (which
    replaces the user's price of that day) and `price-delete` each answer `refresh`; a value the user can mend is an
    error beside its field.
  - **Where:** the catalogue's series view shows the user's 5 newest prices of the series and a button to `prices`;
    the Holding panel's buy-back section has "Your prices" while the user has any, and "Enter a price", opening the
    form on today, when MÁK has no buy-back price within 5 days.
- **Accrued interest, by type** (`conventions.go`, one table): FixMÁP, PMÁP, PEMÁP and MÁP Plusz count Act/Act, a
  regular period of m months paying the annual rate × m ÷ 12 over its actual days, a broken first period counted
  over the notional periods it spans; BMÁP and EMÁP count the annual rate × days ÷ 360; DKJ accrues none. Nothing
  accrues after the record date of a period's coupon, the second business day before its payment (E-2), nor in a
  period whose rate is not announced (rate pending). The table follows the official terms of each type, read on
  2026-11-22, and agrees with MÁK's own accrued interest for all 221 supported series of the recorded answers, to its
  4 decimals (`accrual_test.go`).
- **The `coupons` job** (an owner job, daily at 06:30 Budapest time, after the catalog job, on "Run now",
  and right after a buy or a sale the plugin records) keeps each owner's coupons, MÁP Plusz reinvestments and
  redemptions equal to what MÁK pays them, through the SDK's converge function. Every run computes every row anew
  from the owner's positions (`Call.Positions`, which counts the owner's own buys, sales and transfers too) and the
  stored schedules, so a back-dated buy, sale, edit or delete, or a corrected rate, reaches the posted rows on the
  next run.
  - **Who gets a coupon:** the holder at the close of its record date, the second business day before the payment
    (E-2; `recordDays` in `conventions.go`), as the terms of MÁP Plusz and KELER's rule 9-04 say. A buy dated after E-2 gets none of it; a sale dated after E-2
    keeps it.
  - **The amount** is computed per account and series, on the account's total face at E-2, as the terms do: the
    period's coupon rate, rounded to 0.01 % (EMÁP 0.001 %), as an amount per unit of face, 1 Ft or 1 EUR (0.0175;
    EMÁP to 5 decimals, 0.00948); times the units; rounded half away from zero to whole forints or euro cents. Then it
    is split across the account's portfolios by largest remainder, so that the parts add up to it. The coupon rate
    is by the type's day count: Act/Act types pay the annual rate × the period's months ÷ 12, and a broken first
    period the terms' gp = ga + ga × (dt1 − d0) ÷ (dt1 − dt0) (long) or ga × (d1 − d0) ÷ (d1 − dt1) (short); BMÁP
    and EMÁP pay the annual rate × the days ÷ 360. FixMÁP and MÁP Plusz take the amount per unit from ÁKK's
    schedule (the offering's for the 13 N-series above). The computed amount agrees with ÁKK's for 1,431 of the
    1,433 coupons of the recorded series whose rate is known (`TestCouponAgreesWithAKK`; the floating types against
    ÁKK's cash flows recorded in `testdata/akk-floating`); the two others are N2027/35's first half-years, which
    end on 2023-03-01 for a 29 February that does not exist, and are paid as ÁKK says. The owner's statement checks
    the rule with real coupons.
  - **The rows:** a coupon is an income row per account, portfolio, series and period, naming the instrument, dated
    on the period's end rolled to a business day, settled to cash, gross. A MÁP Plusz coupon before maturity is paid
    in new units: beside the income, a buy of as many units at par (price 1, amount the coupon) in the same
    portfolio, which earn the coupons after it; its last coupon is paid in cash. At maturity, every unit held the day
    before is redeemed: a sell at par, on the rolled maturity date, settled to cash. A DKJ has only this. A period
    whose rate is pending pays nothing yet.
  - **Keys** come from the source's data only: `pay/<series code>/<period end>/<coupon|reinvest|redemption>/<account
    id>/<portfolio id or ->`, the period's end as its source gives it (ÁKK's coupon date, or the rate feed's
    `validTo`), the maturity for a redemption. Each series is converged on its own, under `pay/<code>/`, so a series
    whose schedule cannot be read, whose periods leave a gap or overlap (such as a period MÁK republished with
    another `validFrom`, beside the record the catalog job keeps), whose currency has no known minor unit, or whose
    converge fails, leaves its rows as they are, the summary says why, and the series after it are still posted;
    a MÁP Plusz period is converged before the next one's holders are read, so that its new units count.
  - **The converge function's rules:** a row the owner edited is left as it is, and once the owner edited a coupon of
    an account and period, no other row of it is created beside it; a row the owner
    deleted stays deleted; a write the core refuses is reported and tried again next run; a row dated after the
    owner's today is "not yet". The summary on the Data and jobs page gives the counts.
  - **Which series:** every series the owner ever held, now or in the past (`Call.HeldInstruments`), those
    held today, those the plugin's own rows are of, and any other held at a record date it asks about. A series the
    core lists is asked about only on the record dates from the day it was first held to the day the last of it left,
    or today while some is held; until a MÁP Plusz coupon of it buys new units in the run, which may be held after.
- **Its asset class**: the kind `hu-gov-bond` declares `"assetClass": "bonds"`, so the
  Portfolio screen's allocation by class counts a bond's value under bonds, and a target allocation drifts by it.
- **Valuing a holding** (`value.go`): each lot is
  worth its face × (clean price + interest owed ÷ 100), in the series' currency; a position's value on a date is the
  sum of its lots', rounded once, half away from zero, to whole forints or euro cents.
  - The clean price runs in a straight line, by calendar days, from the lot's price (the clean price per unit of face
    it was bought at) on its purchase date to par on the maturity rolled to a business day, and is par from then. A
    transfer keeps the lot's price and purchase date. A DKJ is pulled to par the same way, with no interest.
  - The interest owed is the running period's accrued interest, up to the close of a coupon's record date (E-2); from
    the day after until the day before the rolled payment date, it is the period's whole coupon instead, for a lot
    held at that close (one that came later, bought without accrued interest, gets none), and the next period accrues
    from its start. From the payment date the coupon is the ledger's, posted by the coupons job, so the value never
    drops by a whole coupon before a payment and never counts one twice. The coupon owed
    is per unit what the coupons job pays (`perUnit`: ÁKK's amount, or the rate rounded as the terms say), so on the
    payment date the value gives up what the ledger gains, but for the rounding of an account's coupon to the minor
    unit. A MÁP Plusz coupon's new units, bought at par, stay at par and accrue with the rest of the holding.
  - A period whose rate is not announced accrues nothing and owes nothing (rule 6). A series whose periods cannot be
    read (its rates or ÁKK schedule missing, or a gap or overlap between two periods), one missing from the catalogue,
    one in a currency the plugin has no minor unit for (only HUF and EUR are known; never rounded to whole units), or
    a lot whose price is not a clean price per unit of face (99.5 for 99.5 %) is "cannot value", with the reason:
    Grodt leaves it out of the figures and marks them partial. Buying and the Holding
    panel's buy-back amount refuse an unknown currency too.
  - One call values every position on every date asked, reading each series once and never the network: 400 dates
    for 20 lots take about 20 ms on an M-series Mac (`value_test.go`).

- **The Holding panel** (the view `holding`, declared as the kind's `panel`), drawn by Grodt on a bond's
  Holding screen, for the screen's scope: an account, a portfolio, or everything. It computes no rule of its own;
  money, dates and numbers are values Grodt writes in the user's format. In `panel.go`:
  - **Buy-back today:** what a sale to MÁK would pay today for the face held: face × (buy-back price + today's
    accrued interest, as a sale's: 0 between a coupon's record date and its payment) ÷ 100, rounded as a purchase
    is, with the price and where it comes from (the user's own price
    for today, labelled "Your price for today"; MÁK's for today; MÁK's for the next business day for a euro series;
    the par window; or an estimate between two days or from one within 5 days, with its dates, each named as the
    user's or MÁK's), the accrued interest and where it comes from, and the face. The price is today's by the price
    rule above; an estimated one marks the amount estimated, and with no price within 5 days there is no amount, and
    the panel says why. In the last 2 business days before maturity it says that MÁK buys none back and redeems the
    series at par, with the first of those days and the redemption date, and no amount. For MÁP Plusz it gives the
    last day of the par window that runs, else the first and last days of the next one. Every date is a row's value,
    which Grodt writes in the user's format, never inside a text. The accrued interest is always today's: MÁK's
    figure when it published one, else the plugin's. The value above it stays pulled to par.
    A Sell button opens the sale form (Selling back, above) while the scope holds face today and the series has not
    matured, in the last 2 business days too, when a sale is recorded from the statement. Buttons lead to the
    user's manual prices of the series: "Your prices", while they have any, and "Enter a price" when MÁK has no
    buy-back price within 5 days. The panel of a holding of 20 lots takes under 1 ms of the plugin's
    own work on the Mac mini (2026-11-24, against the tests' fake ledger and store;
    `TestTheHoldingPanelOf20LotsIsQuick`), far within a view's 5 s.
  - **Terms:** the series, type, currency, issue date, maturity, the rate basis of its type (fixed, inflation-linked,
    DKJ yield, EURIBOR, step-up or discount) and how often it pays a coupon, from its own periods.
  - **Coupon schedule:** each coupon paid is the coupons job's row in the ledger, as it is now, row for row (one the
    owner edited says so); each coming one is expected on its rolled payment date, for the face held at its record
    date, or today when that is still to come, in the amount the coupons job will post (`couponRows`), at the
    period's rate a year, or "Rate pending" and no amount; after the rate feed's last period, "Later coupons" are rate
    pending. A coupon or redemption due that the ledger does not hold says so. Then the redemption at par on the
    rolled maturity. A DKJ shows only its redemption. When the periods cannot be read, it says why, the dates the
    reason names (such as a gap between two periods) as rows' values.
  - A brokerage's scope shows every account: the SDK gives no account's brokerage.

## Development

The SDK `github.com/grodt-app/grodt/sdk` lives in the `sdk/` folder of the `grodt-app/grodt` repository. This plugin
needs SDK v1 and plugin API 2 (`apiVersion` 2 in `manifest.json`). `go.mod` requires it by its tag (`v1.0.0`, tag
`sdk/v1.0.0`). Until that tag exists, or to build against an SDK you are changing, use a **Go workspace that is not
committed** (`go.work` is in `.gitignore`):

```sh
cat > go.work <<'EOF'
go 1.27.5

use .

replace github.com/grodt-app/grodt/sdk => /path/to/grodt/sdk
EOF
```

`go.mod` therefore never carries a `replace`, and nothing has to be taken out before a release. (`use /path/to/sdk`
does not work in place of the `replace`: Go still looks for the tag.) Without a `go.work` file, Go fetches the SDK by
its tag.

Checks, all run on your machine before you push:

```sh
gofmt -l .                  # prints nothing
go vet ./...
go test ./...               # against the recorded answers in testdata/
go tool grodt-plugin build . # bin/linux-arm64, bin/linux-amd64, bin/darwin-arm64
```

The tests use answers recorded from allampapir.hu on 2026-11-22 at about 23:15 Budapest time, settle date
2026-11-23, each stored as the site sent it: the five price groups (259 series: 20 FixMÁP, 18 PMÁP, 13 BMÁP, 3 EMÁP,
4 PEMÁP, 155 MÁP Plusz, 8 DKJ, 14 Babakötvény, 24 KTV) and the rate feed (1,599 records). Only `csrf.json`'s token
is replaced by a made-up one; `csrf-failed.json` is the site's refusal. `testdata/akk/` holds ÁKK's cash flows,
recorded the same night at about 23:39, as sent: one for each of the 175 FixMÁP and MÁP Plusz series of the catalogue,
and N2024/01 (`N240611`), matured. `akk-unknown.json` is ÁKK's answer for a code it does not know, `akk-error.json`
its answer for a query it does not know.

### The live check, by hand

Once before each release, and whenever the site seems to have changed:

```sh
MAK_LIVE=1 go test -run Live -v ./...
```

It sends seven real requests to allampapir.hu and one to ÁKK. It checks that every record and field of both feeds is
still read, that every supported type is still in them, that ÁKK's cash flow of 2027/Q3 still reads into the
schedule recorded, and that the par window rule agrees with the live feed: every MÁP Plusz series the rule puts in
its window on the feed's settle date has a buy-back price of 100, and no other does. It reports each that differs,
taking the coupon dates from the cash flows recorded in `testdata/akk/`, so it sends no request for them; a series
new since then is listed as not checked. Never run it in a loop.

## Release

1. In `grodt`, tag the SDK if its tag does not exist yet, for example `git tag sdk/v1.0.0 && git push origin sdk/v1.0.0`.
2. Here, ignoring any `go.work`: `GOWORK=off go get github.com/grodt-app/grodt/sdk@v1.0.0 && GOWORK=off go mod tidy`.
   This sets the required version and writes the SDK's checksums into `go.sum`. Commit both files.
3. Set `version` in `manifest.json` to the new version, for example `0.1.0`, and commit.
4. Add a section `## X.Y.Z` to `CHANGELOG.md` with what changed, and commit: the release workflow fails without it.
5. Tag and push: `git tag v0.1.0 && git push origin v0.1.0`.

The workflow `release.yml` checks that the tag is `v` plus the manifest's version. It runs vet and the tests, builds
the three binaries with `go tool grodt-plugin build .`, and attaches `mak-v0.1.0.tar.gz` (the folder `mak/` with
`manifest.json` and `bin/`) to the release. The workflow `ci.yml` runs the same checks on every
push and pull request to `main` and on demand.

## License

MIT: see [LICENSE](LICENSE).
