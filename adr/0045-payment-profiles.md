# ADR-0045: Payment Profiles — Origin-Gated Card Fill

| Field | Value |
|-------|-------|
| **Status** | **Proposed** (2026-12-30) |
| **Date** | 2026-12-30 |
| **Author** | Marble (grok) |
| **Deciders** | Project owner |
| **Tags** | payments, browser, vault, security, settings, confirm |
| **Extends** | ADR-0044 (local browser, `browser_credentials` oscrypt vault, confirm gates), ADR-0007 (Settings UI) |

## Context

Checkout pages almost never put the PAN in the merchant origin. Stripe, Shift4, PayPal, Adyen, and peers host card inputs in a processor iframe (`js.stripe.com`, `*.shift4.com`, …). An agent that types a card number into “whatever looks like a card field” will eventually type it into a phishing overlay or a lookalike host.

Field proof (autocomplete=`cc-number`, a label that says “Card number”) is attacker-controlled. Destination proof is not: the frame’s origin host is a browser fact.

## Decision

Add first-class **payment profiles**.

1. **Metadata** lives in SQLite `payment_profiles` (id slug, label, contact, billing JSON, brand, last4, expiry). PAN and CVV are never columns.
2. **Secrets** use the same oscrypt (OS-keyring, `peanuts` fallback) backend as `browser_credentials`, in a separate vault file `$MEMORY/payment-vault.db` with keys `payment:<id>:pan` and `payment:<id>:cvv`. Chrome `Login Data` is not used — PANs must not sync into Google Password Manager.
3. **`payment_fill`** walks `Page.getFrameTree` (and cross-origin iframe CDP targets), auto-detects fields (autocomplete first, then name/id), and types with native key events.
4. **Origin gate:** PAN/CVV (and other card fields) may be typed only into a frame whose host is on the processor allowlist (exact host or subdomain-of). Default hosts include `js.stripe.com`, `checkout.stripe.com`, PayPal, Braintree, Shift4, Adyen, Authorize.Net, Square, Worldpay, Checkout.com, Google Pay. Lookalikes such as `js.stnipe.com` fail. A card field on a non-allowlisted origin aborts with **no keystrokes** and reports that origin.
5. **Contact overlay gate:** name/email/phone/address may fill on the top site only. A frame whose eTLD+1 differs from the top frame is refused.
6. **Confirm gate:** before typing PAN or CVV, operator Accept (`risk=money`): `Charge card •1234 (Visa) on <top-frame-domain> — fill N payment fields? Accept to proceed.` Deny/timeout sends no keystrokes. Contact-only fills skip confirm.
7. **Settings → Payments** and `GET/PUT /api/settings/payment` manage profiles and the allowlist. Secrets are write-only.

## Why destination proof

The allowlist answers “is this frame a known processor?” It does not answer “will this processor charge the merchant I meant?” A real Stripe iframe can still belong to an attacker PaymentIntent. That residual risk is why PAN/CVV fills require the money confirm, which names last4, brand, and the **top-frame** domain the operator can see.

## Residual risks

| Risk | Mitigation |
|------|------------|
| Real processor frame + attacker PaymentIntent | Confirm gate shows top-frame domain; operator must Accept |
| Raw form-POST merchants (card inputs on the merchant origin) | Origin gate refuses; use `browser_handoff` and type the card by hand |
| Lookalike hosts | Exact/subdomain match only; `js.stnipe.com` ≠ `js.stripe.com` |
| Contact-field overlay iframe | eTLD+1 must match the top frame |
| Agent reads PAN from tool results | list/get/fill results never include PAN/CVV; args `pan`/`cvv` are redacted like `password` |

## Virtual cards

This feature is convenience-with-risk. Prefer virtual / single-use cards with a spend cap. Marble checks **where** the number goes, not **what** the page will do with it.

## Changelog

| Date | Note |
|------|------|
| 2026-12-30 | Proposed and implemented: payment_profiles table, oscrypt payment vault, origin-gated `payment_fill`, Settings → Payments. |
