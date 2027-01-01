# Changelog

## 0.11.1

- Fixes "Loading failed: error 502" with a large Sonarr library. Every title without a known match was compared with the whole library several times per page. With the third season that took longer than the 10 seconds Silo allows. Now it takes a fraction of a second, which also makes the page faster in general.

## 0.11.0

- The page also shows the last season, to the left of the current one. Its titles have the same states and can be requested like the others. The page still opens with the current season.
- **Queue**, with **Add series to Sonarr directly** on: a title TheTVDB does not list yet can be reserved. The plugin looks every hour and requests it in Sonarr as soon as it is listed and the season is certain. The card says "In the queue", and a list above the seasons shows what is waiting, what needs you and what was requested lately.
- The page no longer signs you out. Silo ends the sign-in of a plugin page five minutes after its last call, and the page did not call while it was in the background or a dialog was open. That was the cause of the error 401.
- Faster: the page shows the last known state at once and reads Sonarr, Radarr and AniList behind it. The seasons and earlier searches survive when Silo stops the idle plugin.
- Calmer: cards that did not change are no longer redrawn, a short failure is tried again unseen, and a longer one leaves the last state on the page.

## 0.10.6

With **Add series to Sonarr directly** on:

- Every request also sets "Monitor New Seasons" to "All" for the series in Sonarr, so the next season is monitored by itself. Only the seasons you tick are downloaded now. Before, new series were added with "None".
- A sequel TheTVDB does not list yet can be requested if Sonarr has the series: the plugin switches that setting on, and Sonarr takes the season once it is listed.

## 0.10.5

- A new season that Sonarr already monitors is no longer offered as "Request". This happened to announced sequels for which AniList knows only the month and TheTVDB lists episodes without a date. The card now says "In Sonarr" with the episodes, for example 0/12.
- The same goes for a season TheTVDB does not list yet, if Sonarr monitors new seasons of the series by itself ("Monitor New Seasons: All").
- While a season is not over, the card counts the episodes AniList announces if TheTVDB lists fewer.

## 0.10.4

- Tidier covers: every tag has its fixed place. The format is at the top left, the score at the top right. At the bottom, centred, are two lines on every card: whether the series is there, and its state, for example "In Sonarr · 0/24 ep.".

## 0.10.3

- The page keeps itself up to date: it asks every 15 seconds while it is open, and at once when you close a dialog or come back to the tab. Before, you had to reload it.
- Cards of specials follow Sonarr right away. They could show an old state for up to ten minutes while the dialog already had the new one.
- A special that is there no longer asks to be switched on when AniList names no episode count yet.

## 0.10.2

With **Add series to Sonarr directly** on:

- A special that TheTVDB lists under a series' specials (season 0) shows the state of its own episodes in Sonarr. Before, it counted as missing even if its episodes were there.
- The dialog says that the title is a special and which episodes it is. It no longer claims that TheTVDB does not list it, and no longer offers the regular seasons for it. Specials are not requested by the plugin; switch them on in Sonarr.

## 0.10.1

- A sequel whose season is still being checked shows "Checking …" instead of "Request", so a season that Sonarr already monitors is not offered.
- If there is nothing left to request, the dialog says so plainly and has no request button.

## 0.10.0

- **Add series to Sonarr directly** now covers every series, not only those Silo would not recognise as anime. The page then works with TheTVDB's seasons and episodes, as Sonarr counts them:
  - Titles that TheTVDB lists but TMDB does not can be requested.
  - For a sequel, the new season of the series in Sonarr is switched on and searched. Everything else in the series stays as it is.
  - The dialog shows the seasons with their episodes in Sonarr. Without a certain match you pick the series from Sonarr's search, and the page remembers it.
  - Cards show how far the season is, for example "In Sonarr · 3/12 ep.".
- Silo's approval, limits and request list do not apply to these series. Films still go through Silo. With the switch off, everything goes through Silo as before.

## 0.9.2

- Silo's settings form no longer shows empty text fields for the quality profile and root folder. Pick both on the page under **Sonarr options**.

## 0.9.1

- The quality profile and root folder for series added directly are now picked from lists that come from Sonarr: on the page, under **Sonarr options** (admins only). Silo's settings form cannot show such lists. Values already saved there keep working until you pick something.

## 0.9.0

- A series without a TheTVDB number on TMDB can be requested: the plugin finds the number through Sonarr and sends it to Silo.
- New, off by default: **Add to Sonarr directly**. A series that Silo would not recognise as anime, because its TMDB entry has no animation genre, is added to your Sonarr instead of being sent to the wrong one.
- If the match on TheTVDB is not certain, nothing is requested and the page says so.
- A request that Silo accepts but cannot pass on is shown as an error instead of "Requested". Requests that failed are marked *Request failed*.
- The page points out when Silo did not recognise a requested series as anime.

## 0.8.1

- A requested title that is in Sonarr or Radarr always shows "In Sonarr" or "In Radarr" instead of "Downloading", also when Sonarr monitors only single episodes or does not list the season yet.
- A new series that is monitored in Sonarr shows "In Sonarr" even if its season is switched off there.

## 0.8.0

First public release.

- New name: Anime Season Manager.
- The page is in English, or in German for browsers set to German.
- Installation and updates through a Silo plugin repository.
- Sonarr and Radarr need an address as well as an API key; there is no preset address any more. The page tells you if an address is missing.
- New Finish collections have English names ("Fall 2026-Finish"). Installations that already have German ones keep them.
