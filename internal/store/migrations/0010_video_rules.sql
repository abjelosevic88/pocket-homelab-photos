-- Playable videos, new rules (0.23.0, docs/native-library.md): a video plays
-- as it is only with sound browsers play (AAC, MP3; not PCM or AC-3) and its
-- index first; an H.264 one that falls short is remuxed (the picture copied),
-- others are transcoded, HDR tone-mapped to SDR. Every video is looked at
-- again: the video job keeps a copy that still fits (copyFits) and makes only
-- what is missing or was washed out.
UPDATE native_assets SET video_at='' WHERE kind='video' AND video_at<>'';
