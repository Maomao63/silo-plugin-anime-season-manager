# Anime Season Manager for Silo

A plugin for [Silo](https://github.com/Silo-Server/silo-server) that shows the last, the current and the next anime season, tells you what you already have, and lets you request the rest.

<p>
  <img src="https://img.shields.io/badge/Silo-Plugin%20API%20v1-AA5CC3?labelColor=black" alt="Silo plugin API v1">
  <a href="https://github.com/Maomao63/silo-plugin-anime-season-manager/releases/latest"><img src="https://img.shields.io/github/v/release/Maomao63/silo-plugin-anime-season-manager?label=Release&labelColor=black&color=00A4DC" alt="Latest release"></a>
  <a href="https://github.com/Maomao63/silo-plugin-anime-season-manager/releases"><img src="https://img.shields.io/github/downloads/Maomao63/silo-plugin-anime-season-manager/total?label=Downloads&labelColor=black&color=AA5CC3" alt="Downloads"></a>
  <a href="https://github.com/Maomao63/silo-plugin-anime-season-manager/stargazers"><img src="https://img.shields.io/github/stars/Maomao63/silo-plugin-anime-season-manager?style=flat&label=Stars&labelColor=black&color=f2b84b" alt="Stars"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/Maomao63/silo-plugin-anime-season-manager?label=License&labelColor=black&color=555" alt="License Apache-2.0"></a>
</p>

## Features

- **Season overview:** the last, the current and the next season from AniList, most popular first, with cover, genres, studio, start date, episode count and score.
- **Status at a glance:** in your library, requested, or already monitored by Sonarr or Radarr.
- **Requests through Silo:** routing, approval and limits apply as usual. The matching season is already selected.
- **Straight to Sonarr (optional):** series can go to your Sonarr directly, with TheTVDB's seasons and episodes, even if TMDB does not list them yet.
- **Queue:** titles TheTVDB does not list yet can be reserved. The plugin looks every hour and requests them in Sonarr once they are listed.
- **Careful matching:** sequels are matched to the right season by their start date. Uncertain titles are left for you to pick by hand, and titles TMDB does not know yet are marked *Not listed*.
- **Filters:** TV, ONA, films, shorts, title or genre, and "only missing titles".
- **Direct links** to AniList, MyAnimeList, and the title's page in Sonarr or Radarr.
- **Season-Finish (optional):** collects anime that have finished and are complete in Sonarr in a collection such as "Fall 2026-Finish".
- **English and German:** the page follows the language of the browser.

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

If you installed the plugin from a file before, Silo offers no update and no **Install** button for it. Note your settings, uninstall the plugin, and install it from the catalog. Uninstalling deletes its settings, including the API keys.

## Setup

| Setting | What to enter |
| --- | --- |
| **Silo API key** | An API key of your Silo account that may read the account and its profiles and create requests. Without it the page lists the seasons but cannot request. |
| **Silo address** | Leave empty, unless Silo listens somewhere other than `http://127.0.0.1:8080` inside its container. |
| **Season page on** | Switches the page off without removing the plugin. |
| **Finish module on** | Switches Season-Finish on. Off by default. |
| **Sonarr address and API key** | Optional. The address as reachable from the Silo server, for example `http://192.0.2.10:8989`. Both are needed. |
| **Profile** | The Silo profile that gets the Finish collections. Empty means the first profile of the key's account. |
| **Add series to Sonarr directly** | Off by default. Series are requested through Sonarr instead of Silo, see [below](#series-through-sonarr). |
| **Search at once** | Whether Sonarr looks for the episodes of a requested season right away. On by default. |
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

## Series through Sonarr

By default every request goes to Silo, which finds the title on TMDB and passes it on. For new anime that often goes wrong: TMDB lists them late, counts seasons and episodes differently from TheTVDB, or lacks what Silo needs to recognise an anime.

With **Add series to Sonarr directly** on, the page requests series through your Sonarr and TheTVDB instead. Films still go through Silo.

| Title | What happens |
| --- | --- |
| New series | It is added with the picked season monitored, season folders and the series type *Standard*. Sonarr monitors seasons that are listed later by itself (*Monitor New Seasons: All*). |
| Sequel of a series in Sonarr | The new season is switched on and searched, and Sonarr monitors later ones by itself. Its other seasons stay as they are. |
| Sequel TheTVDB does not list yet | If Sonarr has the series, you can request it all the same: Sonarr then monitors new seasons and takes it once it is listed. |
| Series in Sonarr that is switched off | It is switched on with only the picked season. |
| No certain match | You pick the series from Sonarr's search. The page remembers it for this title. If Sonarr already monitors it, **Only save the match** links the two without changing Sonarr. |

- A title TheTVDB does not list yet, in a series Sonarr does not have, can be put in the **queue**. Every hour the plugin looks again and requests it once its series and season are certain. If TheTVDB lists the series but the season is not certain, the list on the page asks you to pick it. You can take titles out at any time.
- Specials (season 0 on TheTVDB) show their state in Sonarr but are not requested. Switch them on in Sonarr by hand.
- Nothing happens without your click. You see the series and its seasons before, except for titles you put in the queue.
- Pick the quality profile and root folder for new series on the page under **Sonarr options**; the lists come from your Sonarr. Only admins see the button. If Sonarr has just one of each, you need not pick anything.
- **Silo's approval, limits and request list do not apply to these series.** Only profiles of the account the API key belongs to can request, and only if Silo allows them to make requests.

With the switch off, the plugin still helps with one gap: if TMDB lacks a series' TheTVDB number, it finds the number through Sonarr and sends it to Silo. If that match is not certain, nothing is requested and the page says so.

## How titles are matched

AniList has no TMDB numbers, so the plugin looks a title up in this order:

1. the community list [Fribb/anime-lists](https://github.com/Fribb/anime-lists), directly or through the previous season;
2. your Sonarr and Radarr libraries, then their search;
3. Silo's own request search.

Only an unambiguous match counts: the same title with the same start date or a fitting year. Titles without a match are tried again every 12 hours. Nothing is ever requested without your click.

## Privacy

- The plugin contacts AniList, GitHub (for the matching list), your Silo server and, if you set them up, your Sonarr and Radarr. There is no telemetry.
- Your browser loads covers from AniList and posters from TMDB.
- Radarr is only read. Sonarr is only read too, unless you switch on **Add series to Sonarr directly**; then the plugin adds series and switches on seasons you requested. It changes nothing else and deletes nothing. In Silo the plugin creates the requests you confirm and manages the Finish collections, where it only moves or removes entries it added itself.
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
