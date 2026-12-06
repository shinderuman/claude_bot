# Mastodon Bot

メンションへの返信、会話の要約、ファクトの記憶、画像認識・SVG生成に対応します。

## 起動

Go 1.24以降とRedisが必要です。

```sh
cp data/.env.example data/.env
```

Mastodonの「設定 → 開発 → 新規アプリケーション」で発行したトークンと、Mastodon・LLM・Redisの接続設定を `data/.env` に記入します。 [設定例](data/.env.example)

```sh
RUN_MAINTENANCE=false go run ./cmd/claude_bot -env data/.env
```

`-env` に指定した個別設定は、共通の `data/.env` より優先されます。

## 動作確認

```sh
go run ./cmd/test_claude -message "こんにちは" data/.env
```

## デプロイ

`deploy.sh` の接続先を設定します。Botごとに `data/.env.<名前>` を用意し、サーバーのSupervisorに `claude_bot_<名前>` を登録します。 [Supervisor設定例](data/supervisord.conf.example)

`./deploy.sh` の「通常デプロイ」で、`data/` の同期、Linux用ビルド、選択したBotの再起動を行います。デプロイ元に `rsync`、配備先に `flock` が必要です。

SSH切断後に `.deploy.lock` が残った場合は、サーバー側でデプロイ処理の終了を確認してから解除します。

メンテナンスデプロイでは、SSHの接続ユーザーとSupervisorがBotを起動するユーザーを揃えます。

## 開発

テストは `go test ./...` で実行します。

## ライセンス

MIT License
