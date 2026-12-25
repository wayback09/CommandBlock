<p align="center"><img src="website/icons/logo.svg" width="128" height="128" alt="CommandBlock logo"></p>

# CommandBlock

Make a Minecraft Java server by describing it. Type what you want, like "survival with land claims for 10 friends". AI picks the plugins, sets up the server and checks that it starts.

Free, for Windows and Linux. You need your own AI key. [Website](https://wayback09.xyz/CommandBlock/)

![CommandBlock building a server](website/screenshots/build-dark.png)

## Download

Get it from the [releases page](https://github.com/wayback09/CommandBlock/releases/latest). This is an early version, so expect some bugs.

- **Windows:** pick the file ending in `amd64.exe`. If Windows warns about an unknown publisher, choose **More info**, then **Run anyway**.
- **Linux:** `.deb` for Ubuntu 24.04 or Debian 13 and newer, `.rpm` for Fedora, `.tar.gz` for others.
- **Mac:** no download yet.

## What it does

- <img src="website/icons/search.svg" width="20" height="20" alt=""> **Finds plugins and mods** on Modrinth and Hangar that fit your Minecraft version.
- <img src="website/icons/chat.svg" width="20" height="20" alt=""> **Shows you a plan first.** Nothing is installed until you approve it.
- <img src="website/icons/generate.svg" width="20" height="20" alt=""> **Writes missing plugins.** If nothing does what you asked, the AI can write a plugin or mod. The plan marks these clearly.
- <img src="website/icons/test.svg" width="20" height="20" alt=""> **Tests the server.** If it crashes, the AI tries to fix it.
- <img src="website/icons/play.svg" width="20" height="20" alt=""> **Runs it on your computer,** with a console and the address to join.
- <img src="website/icons/players.svg" width="20" height="20" alt=""> **Shows who is playing.** Kick, ban, make admins and choose who can join.
- <img src="website/icons/backup.svg" width="20" height="20" alt=""> **Backs up your worlds** when you press the button, on the first start of each day, and before the AI changes anything.
- <img src="website/icons/history.svg" width="20" height="20" alt=""> **Remembers every change,** so you can go back to an earlier version of your server.
- <img src="website/icons/sync.svg" width="20" height="20" alt=""> **Uploads it to a host.** It only sends the files that changed.
- <img src="website/icons/key.svg" width="20" height="20" alt=""> **Uses your own AI key.** Any provider with an OpenAI-compatible API works if the model supports tool calling. The app shows you how to get a free key.

It works with Paper, Fabric and NeoForge, and downloads Java if you need it.

### Hosts

| Host | What happens |
|---|---|
| Calagopus panel | Uploads the changes, restarts the server, and undoes them if it doesn't start |
| SFTP | Uploads the changes, then you restart the server yourself |
| Anything else, such as Aternos | Makes a ZIP for you to upload, and another to undo it |

Uploading leaves your worlds, logs and player data alone.

## Good to know

- Plugins and mods written by AI can do anything on your server, like any other plugin.
- You have to accept the Minecraft EULA yourself. The app never does it for you.
- If something breaks, open **Settings → Activity log** and send the log with an [issue](https://github.com/wayback09/CommandBlock/issues). Keys and passwords are removed from it, but look through it first.

## Build it yourself

You need Go 1.27.4 or newer. On Linux you also need GTK 4.14 or newer. The interface is made with [MyGo](https://github.com/egoist/mygo).

```sh
go tool mygo dev           # run it, and reload when the code changes
go test ./...              # run the tests
go tool mygo build         # make installers in build/
```

### Where things are

| Folder | What's in it |
|---|---|
| `internal/appui` | The app's screens |
| `internal/agent` | Talking to the AI: chat, plan, build and repair |
| `internal/catalog` | Searching Modrinth and Hangar |
| `internal/server` | Installing and running servers and Java |
| `internal/history`, `internal/backup` | Going back to earlier versions, and world backups |
| `internal/generator` | Building plugins and mods the AI writes |
| `internal/hosting`, `internal/deploy` | Uploading to hosts, and undoing it |
| `internal/workspace`, `internal/model` | Saved projects and shared types |
| `internal/netx`, `internal/applog` | Network requests and the activity log |
| `website` | The website |

### Where your data is

Each server has its own folder, `servers/<name>`, in the app's data folder (`~/.config/CommandBlock` on Linux, `%AppData%\CommandBlock` on Windows). The server itself is in `workspace`, and `state` holds the plan and the history of your changes and uploads. World backups are ZIP files in `world-backups`. The activity log is `logs/commandblock.log`.

The AI can only change files inside a server's `workspace` folder. It can't touch `eula.txt`, server files, start scripts or worlds.

## License

[Apache 2.0](LICENSE). See also [NOTICE](NOTICE) and [third-party licenses](THIRD_PARTY_LICENSES.md).

Plugins, mods and settings that CommandBlock makes for you are yours. Not affiliated with Mojang or Microsoft.
