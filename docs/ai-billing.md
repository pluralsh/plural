# AI usage billing

Plural Cloud consoles bill the LLM tokens they spend through Plural's AI proxy. This guide covers how the
usage turns into credits, and the Stripe setup that prices those credits and cuts off trials that use too much.

## How usage flows

1. **Console meters usage where tokens leave Plural.** It meters its own LLM calls, plus every request
   served by nexus (`/ext/ai`). Agent runs and devboxes reach the proxy through nexus, and nexus can also be
   called directly. Only cloud consoles whose AI provider still points at Plural's AI proxy bill anything.
2. **Console normalizes usage into credits per line item**, using the per-token costs in req_llm's model db
   (see "Credits" below). It buffers the credits per node, and every minute it reports whole credits to the
   `recordAiUsage` mutation. Fractions of a credit stay in the buffer for the next report.
3. **Plural sends each line item to its own Stripe meter** as a meter event for the account's Stripe customer.
   Trial accounts without a customer get one created. Each event is identified by
   `{customer id}:{report id}:{line item}`, so Stripe dedupes reports that a console retries. The customer prefix
   matters because Stripe enforces identifier uniqueness across the whole Stripe account, so report ids from
   different accounts must not collide. Only users associated with one of the account's clusters (owners,
   impersonators of an owner, and the account's root user and admins) can report usage, and negative credits
   are rejected.
4. **The metered price for each line item invoices the meter.** Every Stripe-backed subscription carries those
   prices: new checkouts and `createPlatformSubscription` include them, and
   `Core.Services.Payments.backfill_ai_items/0` adds them to existing subscriptions (see "Backfill" below).
5. **Accounts get cut off in two cases**, both exposed as `Account.cutoffAt`:
   - **Trial exhausted:** a Stripe usage alert fires and Plural sets the account's `cutoff_at`. This applies
     until the account has a paid subscription or an enterprise plan. A subscription counts as paid only once
     Stripe reports it `active`. Plural reads the status when it links a checkout or backfilled subscription,
     then keeps it current from `customer.subscription.*` webhooks.
   - **Delinquent:** an invoice payment failed. This applies immediately, with none of the 14-day grace other
     paid features get, because usage keeps generating real token spend while invoices go unpaid. It lasts
     until an invoice is paid, which clears `delinquent_at`.

   Console reads `cutoffAt` from the `account` query it already polls. While it's set, Console refuses LLM
   calls, Nexus answers `402`, and the error says whether billing needs enabling or invoices need paying.

## Credits

One credit is **1M tokens of the benchmark model**, `openai:gpt-5.6-terra`. Other models' tokens are converted
into the number of benchmark tokens that cost the same, using each model's list price in req_llm's model db:

| Line item   | Counts                                                         | Converted with                                              |
|-------------|----------------------------------------------------------------|-------------------------------------------------------------|
| `input`     | prompt tokens; cached prompt tokens at the model's cache rate | `tokens × model input rate ÷ benchmark input rate`          |
| `output`    | completion tokens, minus reasoning tokens                     | `tokens × model output rate ÷ benchmark output rate`        |
| `reasoning` | reasoning tokens                                               | `tokens × model reasoning (or output) rate ÷ benchmark output rate` |

For example, with gpt-5.6-terra at $2/M input and $12/M output, 1M input tokens on a $3/M model is
1.5 input credits.

Models missing from the db are billed at the benchmark rate, and Console logs a warning. The benchmark model is
set by `ai_billing_benchmark` in Console's config.

So a credit's Stripe price is the price of 1M benchmark tokens of that type, plus whatever margin we charge.

## Stripe setup

Do this once per Stripe account (test mode first). The resources are created by hand and wired in through the
helm values in step 5.

### 1. Meters

Create one meter per line item (Billing → Meters):

| Line item   | Event name                    | Aggregation |
|-------------|-------------------------------|-------------|
| `input`     | `plural_ai_input_credits`     | Sum         |
| `output`    | `plural_ai_output_credits`    | Sum         |
| `reasoning` | `plural_ai_reasoning_credits` | Sum         |

Keep the default payload keys: Plural sends the customer as `stripe_customer_id` and the credits as `value`.
If you use other event names, set them in the helm values.

With the API:

```sh
curl https://api.stripe.com/v1/billing/meters -u "$STRIPE_SECRET:" \
  -d display_name="Plural AI input credits" \
  -d event_name=plural_ai_input_credits \
  -d "default_aggregation[formula]=sum" \
  -d "customer_mapping[type]=by_id" \
  -d "customer_mapping[event_payload_key]=stripe_customer_id" \
  -d "value_settings[event_payload_key]=value"
```

### 2. Prices

Create a product (eg "Plural AI credits"). Give it one **usage-based, per-unit, monthly** price per meter, with
the unit price being what we charge per credit. At gpt-5.6-terra list price that's $2 per input credit, and
$12 per output and per reasoning credit, before margin.

```sh
curl https://api.stripe.com/v1/prices -u "$STRIPE_SECRET:" \
  -d product=prod_... \
  -d currency=usd \
  -d unit_amount=200 \
  -d billing_scheme=per_unit \
  -d "recurring[interval]=month" \
  -d "recurring[usage_type]=metered" \
  -d "recurring[meter]=mtr_..."
```

Plural adds these prices to every Stripe-backed subscription itself, so you don't need to edit subscriptions in
Stripe.

### 3. Trial usage alerts

Create a usage threshold alert (Billing → Alerts) on each meter that should gate trials. Set the threshold to the
trial allowance in credits, and leave **Application** at its default of **Any customer** (in the API, send no
`usage_threshold[filters]`):

```sh
curl https://api.stripe.com/v1/billing/alerts -u "$STRIPE_SECRET:" \
  -d alert_type=usage_threshold \
  -d title="Plural AI trial allowance (output)" \
  -d "usage_threshold[meter]=mtr_..." \
  -d "usage_threshold[gte]=5" \
  -d "usage_threshold[recurrence]=one_time"
```

How these alerts behave, from Stripe's [usage alerts guide](https://docs.stripe.com/billing/subscriptions/usage-based/alerts):

- **It fires once per customer.** `one_time`, the only recurrence Stripe offers, is Stripe's "one-time per-customer
  usage alert". It "triggers when a customer exceeds the specified usage level for the first time, and only
  triggers one time per customer, regardless of future usage." With no customer filter, one alert covers every
  customer.
- **Usage from before the alert counts.** Stripe evaluates an alert when new usage is reported, and the evaluation
  includes usage reported before the alert was created. Accounts that already have usage when the alert is
  created trip it on their next report.
- **It only fires for real customers.** Plural creates a Stripe customer for trial accounts on their first usage
  report, so trials are covered.
- **Test clocks don't work.** Alerts don't fire on test clocks, so test the cutoff in a sandbox with real reports.

Output credits cost the most, so they're the natural meter to gate on. You can alert on more than one meter;
any configured alert firing cuts the account off.

Paying accounts trip the same alert, which is harmless: `cutoff_at` only applies while an account has no paid
subscription or enterprise plan. But since the alert fires only once per customer, an account that cancels
billing stays cut off, and Stripe won't alert on it again.

Stripe doesn't document the period over which it sums a customer's usage for these alerts. The guide's "for the
first time" wording suggests all of the customer's usage, but the newer alert notification object reports an
`aggregation_period_start`/`_end`, and its example covers a calendar month. Before launch, check in a sandbox
whether a trial customer's total keeps growing across months.

### 4. Webhook

Add `billing.alert.triggered` to the events sent to Plural's existing Stripe webhook endpoint
(`/api/webhooks/stripe`), alongside the subscription, invoice and checkout events it already receives.

The event only exists from API version `2024-09-30.acacia`, and Stripe shapes webhook payloads with the
*endpoint's* API version, not the one Plural's requests use. If the endpoint is pinned to an older version,
upgrade it first (see Stripe's [webhook versioning guide](https://docs.stripe.com/webhooks/versioning)). Plural's
handler reads only `customer` and `alert.id` from the `billing.alert_triggered` object, and those are stable
across versions.

### 5. Helm values

```yaml
aiBilling:
  lineItems:
    input:
      meterName: plural_ai_input_credits
      priceId: price_...
    output:
      meterName: plural_ai_output_credits
      priceId: price_...
    reasoning:
      meterName: plural_ai_reasoning_credits
      priceId: price_...
  trialAlertIds:
  - alrt_...
```

These map to the `AI_{INPUT,OUTPUT,REASONING}_METER_NAME`, `AI_{INPUT,OUTPUT,REASONING}_PRICE_ID` and
`AI_TRIAL_ALERT_IDS` env vars in the `plural-env` secret.

### 6. Backfill existing subscriptions

Once the prices are configured, run `Core.Services.Payments.backfill_ai_items/0` once by hand during deployment
(eg from a remote shell on the api pod). It is idempotent: it adds any missing AI price to every subscription
that has a Stripe id, and returns `%{updated: n, failed: n}` (failures are logged; re-run to retry). Usage
reported before a subscription has the price isn't invoiced.

## Stripe metering limits that matter here

- **Dedupe window:** Stripe enforces meter event `identifier` uniqueness "within a rolling period of at least
  24 hours". Consoles retry a failed report every minute with the same id, so retries are deduped as long as
  Plural's API isn't down for more than a day.
- **Concurrency:** live mode allows one concurrent meter event call per customer per meter. Two console nodes
  reporting for the same account at the same moment can get rate limited. The report then fails, and the console
  retries it on its next flush with the same id.
- **Timing:** an event is accepted up to 35 days in the past, but usage reported after an invoice finalizes
  isn't added to that invoice or the next one. Reports every minute stay well inside that window.
- **Before a subscription:** usage reported while a customer has no subscription with the price (eg during a
  trial) still counts toward alerts. It isn't invoiced unless the subscription is backdated over that period.
- **Decimals:** meter values accept decimals. Consoles still report whole credits and carry the remainder.

## Rollout order

1. Do the Stripe setup above, then deploy Plural with the helm values. The API must serve `recordAiUsage` and
   `Account.cutoffAt` before consoles ask for them.
2. Deploy Console and nexus. Console adds `cutoffAt` to its account poll, and a Plural API without that field
   fails the poll.
