# Anime Season Manager for Silo

A plugin for [Silo](https://github.com/Silo-Server/silo-server) that shows the current and the next anime season, tells you what you already have, and lets you request the rest.

![Season overview](docs/images/overview.png)

*All pictures use invented titles and drawn covers.*

## Features

- **Season overview:** the current and the next season from AniList, most popular first, with cover, genres, studio, start date, episode count and score.
- **Status at a glance:** in your library, requested, or already monitored by Sonarr or Radarr.
- **Requests through Silo:** routing, approval and limits apply as usual. The matching season is already selected.
- **Careful matching:** sequels are matched to the right season by their start date. Uncertain titles are left for you to pick by hand, and titles TMDB does not know yet are marked *Not listed*.
- **Filters:** TV, ONA, films, shorts, title or genre, and "only missing titles".
- **Direct links** to AniList, MyAnimeList, and the title's page in Sonarr or Radarr.
- **Season-Finish (optional):** collects anime that have finished and are complete in Sonarr in a collection such as "Fall 2026-Finish".
- **English and German:** the page follows the language of the browser.

| Details | Request |
| --- | --- |
| ![Details dialog](docs/images/details.png) | ![Request dialog](docs/images/request.png) |

## Installation

You need a Silo server on Linux (amd64 or arm64) and an admin account.

1. In Silo, open the plugin administration and choose **Add repository**.
2. Enter any name and this **Repository URL**:

   ```
   https://raw.githubusercontent.com/Maomao63/silo-plugin-anime-season-manager/main/catalog.json
   ```

3. Open the **Catalog** tab and install **Anime Season Manager**. Silo points out that it has not reviewed the plugin; that is normal for a repository you added yourself.
4. Fill in the settings below.

New versions then arrive through Silo. Under **Updates** on the plugin's page you choose between *Update automatically*, *Ask before updating* and *Don't check for updates*.

If you installed the plugin from a file before, install it once from the catalog. Files alone never update themselves; your settings are kept.

## Setup

| Setting | What to enter |
| --- | --- |
| **Silo API key** | An API key of your Silo account that may read the account and its profiles and create requests. Without it the page lists the seasons but cannot request. |
| **Silo address** | Leave empty, unless Silo listens somewhere other than `http://127.0.0.1:8080` inside its container. |
| **Season page on** | Switches the page off without removing the plugin. |
| **Finish module on** | Switches Season-Finish on. Off by default. |
| **Sonarr address and API key** | Optional. The address as reachable from the Silo server, for example `http://192.0.2.10:8989`. Both are needed. |
| **Profile** | The Silo profile that gets the Finish collections. Empty means the first profile of the key's account. |
| **Radarr address and API key** | Optional, for example `http://192.0.2.10:7878`. Both are needed. |

Sonarr and Radarr improve the matching, show what they already monitor and add the direct links. The Finish module can stay off for that.

**Why an API key?** The page opens outside the Silo app and cannot use your Silo sign-in, so the plugin sends requests itself. It acts as the profile that opened the page, and only for profiles of the account the key belongs to. Other accounts see the list without request buttons and without Sonarr or Radarr links.

## Season-Finish

Every 6 hours, or at once with **Check Finish now**, the plugin looks for anime that are ready to be watched in one go.

- **Finished** means: AniList lists the season as finished, and Sonarr has a file for every episode and knows at least as many episodes as AniList.
- An anime goes into the collection of the season in which it **ends**. A finale in the first three weeks of a season still counts for the season before if the anime started there.
- If the episode count grows, the title leaves the collection until all episodes are there.
- A title you remove stays out until its episode count changes. A Finish collection you delete stays deleted.
- If AniList, Sonarr or Silo cannot be reached, the run stops and changes nothing.

## How titles are matched

AniList has no TMDB numbers, so the plugin looks a title up in this order:

1. the community list [Fribb/anime-lists](https://github.com/Fribb/anime-lists), directly or through the previous season;
2. your Sonarr and Radarr libraries, then their search (nothing is added there);
3. Silo's own request search.

Only an unambiguous match counts: the same title with the same start date or a fitting year. Titles without a match are tried again every 12 hours. Nothing is ever requested without your click.

## Privacy

- The plugin contacts AniList, GitHub (for the matching list), your Silo server and, if you set them up, your Sonarr and Radarr. There is no telemetry.
- Your browser loads covers from AniList and posters from TMDB.
- Sonarr and Radarr are only read. In Silo the plugin creates the requests you confirm and manages the Finish collections, where it only moves or removes entries it added itself.
- API keys are stored in Silo's plugin settings and are not written to the log.

## Building

Needs Go (version in `go.mod`), `make` and Python 3.

```bash
make test      # all tests
make package   # dist/silo-plugin-anime-season-manager-linux-amd64.zip
```

For a release, set `version` in `manifest.json`, add it to `CHANGELOG.md`, and push the tag `v<version>`. The workflow tests, builds and signs the binaries, publishes the release and updates `catalog.json`.

## License

[Apache-2.0](LICENSE). This is an independent project, not affiliated with Silo, AniList, TMDB, Sonarr or Radarr.
