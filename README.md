# mx2tg

Personal **Matrix → Telegram Forum Topics** bidirectional bridge.

Logs in to Matrix as a normal device on your own account (with pure-Go E2EE via `mautrix-go` + `goolm`, zero bots added to your DMs) and maps each Matrix DM (and any manually bound group room) to a dedicated Topic inside a Telegram Forum Supergroup.

## Features

- **Invisible to Matrix peers**: Runs as a normal device on your Matrix account — DMs stay pure 2-person rooms without inviting any bridge bot.
- **Native E2EE + Cross-signing verification**: Uses `mautrix-go` `cryptohelper` + `goolm` (`CGO_ENABLED=0`) and supports verifying/cross-signing the device with your Matrix SSSS Recovery Key (`recovery_key` config or `/verify`).
- **Auto-created Forum Topics**: Incoming Matrix DMs (and auto-accepted DM invites) automatically create a dedicated Topic in your Telegram Supergroup.
- **Rich bidirectional sync**:
  - Text, reply quotes, photos, videos, audio/voice, stickers, documents (with transparent Matrix E2EE media encryption/decryption).
  - Message edits (both directions), Matrix redactions → Telegram deletions, `/del` reply on Telegram → Matrix redaction.
  - Emoji reactions in both directions.
  - Matrix typing indicators forwarded to the corresponding Telegram Topic.
  - Automatic Matrix read receipts (`m.read` / `m.fully_read`) when replying or reacting in Telegram, plus `/read`.
  - Echo suppression for messages sent from Telegram, while mirroring messages sent from other Matrix clients (`[You]`).
- **Group room support**: Manually bind any joined Matrix group room with `/rooms` and `/bind !roomid:domain`.

## Telegram Setup

1. Create a bot via [@BotFather](https://t.me/BotFather) and copy its `bot_token`.
   - Disable Group Privacy (`/setprivacy` → `Disable`) so the bot can read your messages in the supergroup.
2. Create a private Telegram Supergroup and enable **Topics** (Forum mode).
3. Add your bot to the supergroup as an **Administrator** with permissions:
   - Manage Topics
   - Delete Messages
   - Send / Edit Messages & Media
4. Get the supergroup ID (e.g. `-100...`) and your Telegram user ID.

## Configuration & Login

Copy `config.example.toml` to `config.toml` and fill in your values (or pass secrets via environment variables `MX2TG_MATRIX_ACCESS_TOKEN`, `MX2TG_MATRIX_DEVICE_ID`, `MX2TG_MATRIX_RECOVERY_KEY`, `MX2TG_TELEGRAM_BOT_TOKEN`). Passwords are never stored in `config.toml`.

### Login (`mx2tg login`)

- **SSO / Pocket ID (default)**:
  ```sh
  mx2tg login --config config.toml
  ```
  Auto-detects the homeserver's `m.login.sso` provider (e.g. Pocket ID), starts a temporary local callback server, prints the browser login URL, and persists `access_token` + `device_id` into `<data_dir>/mx2tg.db`. On headless servers you can forward the port (`--listen 127.0.0.1:8765`) or exchange a token directly with `mx2tg login --token <login_token>`.
- **Password (interactive, no echo)**:
  ```sh
  mx2tg login --password --config config.toml
  ```
  Prompts for your Matrix password without echoing it to the terminal and saves only the resulting device session (`access_token` + `device_id`) in `<data_dir>/mx2tg.db`.

Then start the bridge:

```sh
mx2tg --config config.toml
```

## Commands (inside the Telegram Supergroup)

- `/dm @user:domain [message]` — Find or create a Matrix DM and open its Topic
- `/rooms` — List joined Matrix rooms and their IDs
- `/bind !roomid:domain` — Bridge any Matrix room (in General: creates a new Topic; inside an existing Topic: binds that Topic)
- `/unbind` — Unbind the current Topic
- `/read` — Mark the latest peer message as read on Matrix
- `/del` — Reply to a bridged message to redact it on Matrix
- `/verify <recovery_key>` — Cross-sign & verify this Matrix device (command message is deleted immediately)
- `/status` — Show Matrix account, device ID, E2EE verification status, and bound topic count
- `/help` — Show command list

## License

[MIT](./LICENSE) © 2026 [Ray](https://github.com/so1ve)
