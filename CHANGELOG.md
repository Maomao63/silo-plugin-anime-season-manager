# Changelog

## 0.9.3

- With **Add series to Sonarr directly** on, the plugin checks a season after requesting it through Silo. If TMDB lists fewer episodes than TheTVDB, Silo monitors only those and leaves the season off; the plugin now switches the whole season on, so later episodes are not missed.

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
