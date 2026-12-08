# BlakPath

> **Public code. Open for audit.** This repository is public under
> [`yumaitau`](https://github.com/yumaitau) and licensed under AGPL-3.0-only
> ([`LICENSE`](LICENSE)).

BlakPath is a trusted, community-controlled workspace for **Confirmation of Aboriginality (CoA)**, built with **Laravel for Rust** (`laravel-rust`) and **Inertia v3 + React 19 + TypeScript + Tailwind CSS v4**.

## The one rule everything else serves

> **BlakPath never determines Aboriginality.**
>
> The software does not score, rank, predict, infer, auto-approve, or auto-reject. Authority rests **entirely with authorised humans inside the relevant Aboriginal or Torres Strait Islander organisation.**

## Tech Stack

- **Backend**: [Laravel for Rust](https://laravel.com) (`laravel-rust` 0.2, Tokio, SQLx, forward-only Rust migrations, database queue & scheduler)
- **Frontend**: Inertia v3 + React 19 + TypeScript + Tailwind CSS v4 + Vite
- **Database**: PostgreSQL 18 (production / homelab) and SQLite (fast in-memory tests & local dev)
- **Security & Governance**:
  - Strict DB-verified tenant isolation (`organisation_id`) and team/client boundaries
  - 50-permission RBAC catalogue across 11 system roles
  - Append-only, hash-chained audit trail with PostgreSQL immutability trigger and zero-PII redaction
  - Fail-secure evidence quarantine with ClamAV `zINSTREAM` / EICAR malware scanning
  - Cryptographically sealed A4 PDF + QR certificates with offline public verification and salted holder-name checks
  - Single-use tokenised public forms, correspondence letters, consent-gated representatives, two-person retention policies, break-glass approvals, and triple-gated read-only MCP

## Local Development

```bash
cp .env.example .env
laravel key:generate
npm install
npm run build
laravel migrate
laravel db:seed
laravel blakpath:seed-e2e --force
npm run dev
```

## Verification & Testing

```bash
cargo test                # Rust HTTP feature, isolation, crypto, audit & quarantine tests
cargo clippy --all-targets
npm run types:check       # TypeScript strict typecheck
npm run build             # Production Vite asset bundle
npm run test:e2e          # Playwright end-to-end tests
```
