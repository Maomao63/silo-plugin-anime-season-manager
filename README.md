<h1 align="center">Anime Season Manager for Silo</h1>

<p align="center">
  <b>Browse the anime season, see what you already have, and request the rest.</b><br>
  A plugin for <a href="https://github.com/Silo-Server/silo-server">Silo</a>, with optional Sonarr and Radarr support.
</p>

<p align="center">
  <a href="https://github.com/Maomao63/silo-plugin-anime-season-manager/releases/latest"><img src="https://img.shields.io/github/v/release/Maomao63/silo-plugin-anime-season-manager?label=Release&labelColor=black&color=00A4DC" alt="Latest release"></a>
  <img src="https://img.shields.io/badge/Silo-Plugin%20API%20v1-AA5CC3?labelColor=black" alt="Silo plugin API v1">
  <a href="https://github.com/Maomao63/silo-plugin-anime-season-manager/releases"><img src="https://img.shields.io/github/downloads/Maomao63/silo-plugin-anime-season-manager/total?label=Downloads&labelColor=black&color=AA5CC3" alt="Downloads"></a>
  <a href="https://github.com/Maomao63/silo-plugin-anime-season-manager/stargazers"><img src="https://img.shields.io/github/stars/Maomao63/silo-plugin-anime-season-manager?style=flat&label=Stars&labelColor=black&color=f2b84b" alt="Stars"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/Maomao63/silo-plugin-anime-season-manager?label=License&labelColor=black&color=555" alt="License Apache-2.0"></a>
</p>

<p align="center">
  <a href="#-features"><b>Features</b></a> ·
  <a href="#-install"><b>Install</b></a> ·
  <a href="#-setup"><b>Setup</b></a> ·
  <a href="#-requesting-series"><b>Requests</b></a> ·
  <a href="#-the-queue"><b>Queue</b></a> ·
  <a href="#-season-finish"><b>Season-Finish</b></a> ·
  <a href="#-faq"><b>FAQ</b></a> ·
  <a href="CHANGELOG.md"><b>Changelog</b></a>
</p>

<p align="center">
  <img src="docs/season.png" alt="The season page: cards with cover, score, and whether each anime is in Silo or Sonarr" width="900">
  <br><sub>All titles and covers in these pictures are made up.</sub>
</p>

## What is it for?

Every three months dozens of new anime start. This plugin puts them on one page in Silo and answers three questions for each:

- **Do I have it?** Your Silo library, Sonarr and Radarr are checked for you.
- **How far is it?** Each card shows the episodes, for example *In Sonarr · 3/12 ep.*
- **Can I get it?** One click requests it, with the right season already selected.

## ✨ Features

| | |
| --- | --- |
| 📅 **Three seasons** | The last, the current and the next season from AniList, most popular first. |
| 👀 **Status at a glance** | In your library, requested, monitored in Sonarr or Radarr, or not listed yet. The page keeps itself up to date. |
| 📥 **Requests** | Through Silo, or [straight to Sonarr](#-requesting-series) with the seasons of TheTVDB. |
| ⏳ **Queue** | Reserve anime that TheTVDB does not list yet. They are [requested by themselves](#-the-queue) once they are. |
| 🎯 **Careful matching** | Sequels lead to the right season of their series. If a match is not certain, you decide. |
| 🏁 **Season-Finish** | Optional: collects anime that are [finished and complete](#-season-finish) in a collection. |
| 🔎 **Filters and links** | TV, ONA, films, shorts, title, genre or only what is missing. Links to AniList, MyAnimeList, Sonarr and Radarr. |
| 🌍 **Two languages** | English and German, following your browser. |

## ⚡ Install

You need a Silo server on Linux (amd64 or arm64) and an admin account.

1. In Silo, open the plugin administration and choose **Add repository**.
2. Enter any name and this **Repository URL**:

   ```
   https://raw.githubusercontent.com/Maomao63/silo-plugin-anime-season-manager/main/catalog.json
   ```

3. Open the **Catalog** tab and install **Anime Season Manager**.
4. Enter your [settings](#-setup). The page then appears in the sidebar.

Silo points out that it has not reviewed the plugin. That is normal for a repository you added yourself.

**Updates** arrive through Silo. On the plugin's page you choose whether they are installed automatically.

## 🔧 Setup

Only the Silo API key is needed to request titles. Everything else is optional.

| Setting | What to enter |
| --- | --- |
| **Silo API key** | An API key of your Silo account that may read the account and its profiles and create requests. Without it the page shows the seasons but cannot request. |
| **Silo address** | Leave empty, unless Silo listens somewhere other than `http://127.0.0.1:8080` inside its container. |
| **Season page on** | Switches the page off without removing the plugin. |
| **Sonarr address and API key** | As reachable from the Silo server, for example `http://192.0.2.10:8989`. |
| **Radarr address and API key** | The same for films, for example `http://192.0.2.10:7878`. |
| **Add series to Sonarr directly** | Requests series in Sonarr instead of Silo and switches the queue on. Off by default. |
| **Search at once** | Whether Sonarr looks for the episodes of a requested season right away. On by default. |
| **Finish module on** | Switches [Season-Finish](#-season-finish) on. Off by default. |
| **Profile** | The Silo profile that gets the Finish collections. Empty means the first profile of the key's account. |

> [!TIP]
> Connect Sonarr and Radarr even if you request through Silo. They improve the matching and show what is already monitored.

## 📥 Requesting series

<p align="center">
  <img src="docs/request.png" alt="The request dialog with the new season already ticked" width="680">
</p>

You choose one of two ways. Films always go through Silo.

| | Through Silo *(default)* | Straight to Sonarr |
| --- | --- | --- |
| **Seasons and episodes** | As TMDB counts them | As TheTVDB and Sonarr count them |
| **New anime** | Once TMDB lists them | Often earlier, as TMDB is not needed |
| **Silo's approval, limits and request list** | Apply | Do **not** apply |
| **Queue** | No | Yes |

**Why straight to Sonarr?** TMDB often lists new anime late and counts seasons differently from TheTVDB, which Sonarr uses. Requests then fail or fetch the wrong episodes.

With **Add series to Sonarr directly** on, this happens:

| Title | What the plugin does |
| --- | --- |
| New series | Adds it with the seasons you ticked. |
| New season of a series in Sonarr | Switches the season on and leaves the others as they are. |
| Season TheTVDB does not list yet | If Sonarr has the series, Sonarr takes the season by itself once it is listed. Otherwise you can use the [queue](#-the-queue). |
| No certain match | Lets you pick the series yourself and remembers it. **Only save the match** links a title without changing Sonarr. |
| Special (season 0) | Shows its state, but does not request it. Switch it on in Sonarr by hand. |

- Every request also sets *Monitor New Seasons* to *All*, so Sonarr monitors later seasons by itself.
- An admin picks the quality profile and root folder on the page under **Sonarr options**. If Sonarr has just one of each, there is nothing to pick.

## ⏳ The queue

<p align="center">
  <img src="docs/queue.png" alt="The queue: two titles waiting for TheTVDB" width="900">
</p>

Some anime are announced long before TheTVDB lists them. Click **Reserve** and the plugin takes care of the rest:

1. The title waits in the queue, and its card says *In the queue*.
2. Every hour the plugin looks whether TheTVDB lists it.
3. Once the series **and** the season are certain, it is requested in Sonarr.

If TheTVDB lists the series but the season is not clear, nothing is requested. The list then says **Needs you**, and you pick the season. You can take a title out at any time.

The queue needs **Add series to Sonarr directly** and is for series only.

## 🏁 Season-Finish

For everyone who likes to watch a season in one go: the plugin collects anime that are completely there in a Silo collection such as **Fall 2026-Finish**. It checks every 6 hours, or at once with **Check Finish now**.

- **Finished** means: AniList lists the anime as finished, and Sonarr has a file for every episode and knows at least as many as AniList.
- An anime belongs to the season in which it **ends**. A finale in the first three weeks of a season still counts for the season before if the anime started there.
- If more episodes are added, the title leaves the collection until they are there too.
- Titles you remove stay out until their episode count changes. A collection you delete stays deleted.
- If AniList, Sonarr or Silo cannot be reached, nothing changes.

## ❓ FAQ

<details>
<summary><b>Why does the plugin need an API key of my own Silo?</b></summary>
<br>

The page opens outside the Silo app and cannot use your sign-in to request titles. The plugin therefore sends requests itself, as the profile that opened the page. This works only for profiles of the account the key belongs to. Other accounts see the seasons without request buttons and without links to Sonarr or Radarr.
</details>

<details>
<summary><b>A title says "Not listed". What does that mean?</b></summary>
<br>

AniList knows the anime, but TheTVDB (or TMDB, for requests through Silo) does not list it yet. The plugin looks again every 12 hours. With the queue it looks every hour and requests the title for you.
</details>

<details>
<summary><b>How does the plugin know which series a title is?</b></summary>
<br>

AniList has no TheTVDB or TMDB numbers, so the plugin looks in this order:

1. the community list [Fribb/anime-lists](https://github.com/Fribb/anime-lists), directly or through the season before;
2. your Sonarr and Radarr libraries, then their search;
3. Silo's own request search.

Only an unambiguous match counts: the same title with the same start date or a fitting year.
</details>

<details>
<summary><b>The page says that my sign-in has run out.</b></summary>
<br>

Silo signs plugin pages out five minutes after their last call. The page stays signed in while it is open, but not while your computer sleeps. Open it again from Silo's sidebar.
</details>

<details>
<summary><b>I installed the plugin from a file. Why do I get no updates?</b></summary>
<br>

Silo offers updates only for plugins from a repository. Note your settings, uninstall the plugin and install it from the catalog. Uninstalling deletes its settings, including the API keys.
</details>

## 🔒 Privacy and access

- The plugin contacts AniList, GitHub (for the matching list), your Silo server and the Sonarr and Radarr you set up. **There is no telemetry.**
- Your browser loads covers from AniList and posters from TMDB.
- **Radarr** is only read. **Sonarr** is only read too, unless you switch on *Add series to Sonarr directly*. The plugin then adds series and changes what they monitor for your requests and queued titles. It never deletes anything there.
- In **Silo** it creates the requests you confirm and manages the Finish collections, where it only moves or removes entries it added itself.
- API keys are stored in Silo's plugin settings and are not written to the log.

## 🛠️ Building

Needs Go (version in `go.mod`), `make` and Python 3.

```bash
make test      # all tests
make package   # dist/silo-plugin-anime-season-manager-linux-amd64.zip
```

For a release, set `version` in `manifest.json`, add it to `CHANGELOG.md`, and push the tag `v<version>`. The workflow tests, builds and signs the binaries, publishes the release and updates `catalog.json`.

## 💬 Feedback

Found a bug or got an idea? Open an [issue](https://github.com/Maomao63/silo-plugin-anime-season-manager/issues).

Using Jellyfin? There is a [sister plugin](https://github.com/Maomao63/jellyfin-plugin-anime-season) for it.

## 📄 License

[Apache-2.0](LICENSE). This is an independent project, not affiliated with Silo, AniList, TheTVDB, TMDB, Sonarr or Radarr.
