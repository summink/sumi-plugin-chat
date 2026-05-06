# Sumi Plugin Chat

## Description

Start a local AI chat web service for Sumi. The plugin launches a local web UI for API key management, conversations, and import/export, and stores all chat data on the machine running the service.

## Install

```bash
sumi plugin add chat@latest
```

## Usage

```bash
sumi chat [port]
```

### Arguments

- `port` - Local HTTP port for the web service.
  - Default: `7860`

After startup, open the printed local URL in your browser. The server stores settings and chat history in the local user config directory under `sumi-plugin-chat/data.json`.
