package qbtapi

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hekmon/cunits/v3"
)

// Offline regression tests: they decode/encode payloads captured from real qBittorrent v5 servers
// and do not need a running server (unlike the domain scenario integration tests).

// Captured from qBittorrent v5.0.0 /api/v2/torrents/info (share limits set to 90 / 30 minutes on the
// first entry, second entry is a magnet without metadata).
const offlineTorrentListPayload = `[
{"added_on":1795532260,"amount_left":129302391,"auto_tmm":false,"availability":0,"category":"","comment":"WebTorrent <https://webtorrent.io>","completed":0,"completion_on":-1,"content_path":"/downloads/Sintel","dl_limit":0,"dlspeed":0,"download_path":"","downloaded":0,"downloaded_session":0,"eta":8640000,"f_l_piece_prio":false,"force_start":false,"has_metadata":true,"hash":"08ada5a7a6183aae1e09d831df6748d566095a10","inactive_seeding_time_limit":30,"infohash_v1":"08ada5a7a6183aae1e09d831df6748d566095a10","infohash_v2":"","last_activity":1795532260,"magnet_uri":"magnet:?xt=urn:btih:08ada5a7a6183aae1e09d831df6748d566095a10&dn=Sintel&tr=udp%3A%2F%2Ftracker.opentrackr.org%3A1337&ws=https://webtorrent.io/torrents/","max_inactive_seeding_time":30,"max_ratio":2,"max_seeding_time":90,"name":"Sintel","num_complete":0,"num_incomplete":0,"num_leechs":0,"num_seeds":0,"popularity":0,"priority":2,"private":false,"progress":0,"ratio":0,"ratio_limit":2,"reannounce":0,"root_path":"/downloads/Sintel","save_path":"/downloads","seeding_time":0,"seeding_time_limit":90,"seen_complete":-1,"seq_dl":false,"size":129302391,"state":"stoppedDL","super_seeding":false,"tags":"","time_active":0,"total_size":129302391,"tracker":"","trackers_count":8,"up_limit":0,"uploaded":0,"uploaded_session":0,"upspeed":0},
{"added_on":1795532259,"amount_left":0,"auto_tmm":false,"availability":0,"category":"","comment":"","completed":0,"completion_on":-1,"content_path":"/downloads/Big Buck Bunny","dl_limit":0,"dlspeed":0,"download_path":"","downloaded":0,"downloaded_session":0,"eta":8640000,"f_l_piece_prio":false,"force_start":false,"has_metadata":false,"hash":"dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c","inactive_seeding_time_limit":-2,"infohash_v1":"dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c","infohash_v2":"","last_activity":1795532259,"magnet_uri":"magnet:?xt=urn:btih:dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c&dn=Big%20Buck%20Bunny","max_inactive_seeding_time":-1,"max_ratio":-1,"max_seeding_time":-1,"name":"Big Buck Bunny","num_complete":0,"num_incomplete":0,"num_leechs":0,"num_seeds":0,"popularity":0,"priority":1,"private":null,"progress":0,"ratio":0,"ratio_limit":-2,"reannounce":0,"root_path":"","save_path":"/downloads","seeding_time":0,"seeding_time_limit":-2,"seen_complete":-1,"seq_dl":false,"size":0,"state":"stoppedDL","super_seeding":false,"tags":"","time_active":0,"total_size":-1,"tracker":"","trackers_count":0,"up_limit":0,"uploaded":0,"uploaded_session":0,"upspeed":0}
]`

// Captured from qBittorrent v5.3.1 /api/v2/torrents/info: a torrent added from a file (stopped, with an
// incomplete folder), carrying every key added since v5.0 (connections_*, piece_*, share_limit*, ...).
const offlineTorrentInfo531Payload = `{"added_on":1795532265,"amount_left":129302391,"auto_tmm":false,"availability":0,"category":"","comment":"WebTorrent <https://webtorrent.io>","completed":0,"completion_on":-1,"connections_count":0,"connections_limit":100,"content_path":"/downloads/temp/Sintel","created_by":"WebTorrent <https://webtorrent.io>","creation_date":1490916637,"dl_limit":0,"dlspeed":0,"download_path":"/downloads/temp","downloaded":0,"downloaded_session":0,"eta":8640000,"f_l_piece_prio":false,"force_start":false,"has_metadata":true,"hash":"08ada5a7a6183aae1e09d831df6748d566095a10","inactive_seeding_time_limit":-2,"infohash_v1":"08ada5a7a6183aae1e09d831df6748d566095a10","infohash_v2":"","last_activity":1795532265,"magnet_uri":"magnet:?xt=urn:btih:08ada5a7a6183aae1e09d831df6748d566095a10&dn=Sintel&xl=129302391&tr=udp%3A%2F%2Ftracker.opentrackr.org%3A1337","max_inactive_seeding_time":-1,"max_ratio":-1,"max_seeding_time":-1,"name":"Sintel","num_complete":0,"num_incomplete":0,"num_leechs":0,"num_seeds":0,"piece_size":131072,"pieces_have":0,"pieces_num":987,"popularity":0,"priority":2,"private":false,"progress":0,"ratio":0,"ratio_limit":-2,"reannounce":0,"root_path":"/downloads/temp/Sintel","save_path":"/downloads","seeding_time":0,"seeding_time_limit":-2,"seen_complete":-1,"seq_dl":false,"share_limit_action":"Default","share_limits_mode":"Default","size":129302391,"state":"stoppedDL","super_seeding":false,"tags":"","time_active":0,"total_size":129302391,"total_wasted":0,"tracker":"udp://tracker.leechers-paradise.org:6969","trackers_count":8,"up_limit":0,"uploaded":0,"uploaded_session":0,"upspeed":0}`

// Captured from qBittorrent v5.3.1 /api/v2/torrents/properties for a magnet without metadata.
const offlinePropertiesNoMetadataPayload = `{"addition_date":1795532264,"availability":0,"comment":"","completion_date":-1,"created_by":"","creation_date":-1,"dl_limit":-1,"dl_speed":0,"dl_speed_avg":-1,"download_path":"/downloads/temp","eta":8640000,"has_metadata":false,"hash":"dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c","infohash_v1":"dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c","infohash_v2":"","is_private":false,"last_seen":-1,"name":"Big Buck Bunny","nb_connections":0,"nb_connections_limit":100,"peers":0,"peers_total":0,"piece_size":-1,"pieces_have":0,"pieces_num":-1,"popularity":0,"private":null,"progress":0,"reannounce":0,"save_path":"/downloads","seeding_time":0,"seeds":0,"seeds_total":0,"share_ratio":0,"time_elapsed":0,"total_downloaded":0,"total_downloaded_session":0,"total_size":-1,"total_uploaded":0,"total_uploaded_session":0,"total_wasted":0,"up_limit":-1,"up_speed":0,"up_speed_avg":-1}`

// Captured from qBittorrent v5.3.1 /api/v2/torrents/properties for a torrent added from a file (1 MiB/s download limit).
const offlinePropertiesPayload = `{"addition_date":1795532265,"availability":0,"comment":"WebTorrent <https://webtorrent.io>","completion_date":-1,"created_by":"WebTorrent <https://webtorrent.io>","creation_date":1490916637,"dl_limit":1048576,"dl_speed":0,"dl_speed_avg":-1,"download_path":"/downloads/temp","eta":8640000,"has_metadata":true,"hash":"08ada5a7a6183aae1e09d831df6748d566095a10","infohash_v1":"08ada5a7a6183aae1e09d831df6748d566095a10","infohash_v2":"","is_private":false,"last_seen":-1,"name":"Sintel","nb_connections":0,"nb_connections_limit":100,"peers":0,"peers_total":0,"piece_size":131072,"pieces_have":0,"pieces_num":987,"popularity":0,"private":false,"progress":0,"reannounce":0,"save_path":"/downloads","seeding_time":0,"seeds":0,"seeds_total":0,"share_ratio":0,"time_elapsed":0,"total_downloaded":0,"total_downloaded_session":0,"total_size":129302391,"total_uploaded":0,"total_uploaded_session":0,"total_wasted":0,"up_limit":-1,"up_speed":0,"up_speed_avg":-1}`

// Captured from qBittorrent v5.3.1 /api/v2/torrents/trackers (trimmed to the 3 pseudo-entries and one
// tracker), plus a synthetic tracker with an endpoint as sent after an announce.
const offlineTrackersPayload = `[{"msg":"","num_downloaded":0,"num_leeches":0,"num_peers":0,"num_seeds":0,"status":2,"tier":-1,"url":"** [DHT] **"},{"msg":"","num_downloaded":0,"num_leeches":0,"num_peers":0,"num_seeds":0,"status":2,"tier":-1,"url":"** [PeX] **"},{"msg":"","num_downloaded":0,"num_leeches":0,"num_peers":0,"num_seeds":0,"status":0,"tier":-1,"url":"** [LSD] **"},{"endpoints":[],"min_announce":0,"msg":"","next_announce":0,"num_downloaded":-1,"num_leeches":-1,"num_peers":-1,"num_seeds":-1,"status":1,"tier":0,"updating":false,"url":"udp://tracker.leechers-paradise.org:6969"},
{"endpoints":[{"bt_version":1,"min_announce":1795532300,"msg":"Connection refused","name":"172.17.0.2:6881","next_announce":1795532400,"num_downloaded":-1,"num_leeches":-1,"num_peers":-1,"num_seeds":-1,"status":6,"updating":false}],"min_announce":1795532300,"msg":"Connection refused","next_announce":1795532400,"num_downloaded":-1,"num_leeches":-1,"num_peers":-1,"num_seeds":-1,"status":6,"tier":1,"updating":true,"url":"http://127.0.0.1:9999/announce"}]`

// Captured from qBittorrent v5.0.0 /api/v2/torrents/trackers: no announce times nor endpoints.
const offlineTrackers500Payload = `[{"msg":"","num_downloaded":0,"num_leeches":0,"num_peers":0,"num_seeds":0,"status":2,"tier":-1,"url":"** [DHT] **"},{"msg":"","num_downloaded":-1,"num_leeches":-1,"num_peers":-1,"num_seeds":-1,"status":1,"tier":0,"url":"udp://tracker.opentrackr.org:1337"}]`

// Captured /api/v2/torrents/add bodies: qBittorrent v5.3.1 for one duplicate magnet + one new .torrent file
// in the same call, and v5.0.0 for the same call ("Ok.") and for a duplicate only ("Fails.").
const (
	offlineAddPartial531Body = `{"added_torrent_ids":["08ada5a7a6183aae1e09d831df6748d566095a10"],"failure_count":1,"pending_count":0,"success_count":1}`
	offlineAddPartial500Body = `Ok.`
	offlineAddDup500Body     = `Fails.`
)

// Captured /api/v2/torrents/categories from qBittorrent v5.3.1 and v5.0.0 for the same three categories:
// a download path enabled with share limits, a download path disabled, and everything left to default.
const (
	offlineCategories531Payload = `{"capA":{"download_path":"/downloads/a_inc","inactive_seeding_time_limit":-1,"name":"capA","ratio_limit":1.5,"savePath":"/downloads/a","seeding_time_limit":90,"share_limit_action":"Stop","share_limits_mode":"MatchAll"},"capB":{"download_path":false,"inactive_seeding_time_limit":-2,"name":"capB","ratio_limit":-2,"savePath":"/downloads/b","seeding_time_limit":-2,"share_limit_action":"Default","share_limits_mode":"Default"},"capC":{"download_path":null,"inactive_seeding_time_limit":-2,"name":"capC","ratio_limit":-2,"savePath":"","seeding_time_limit":-2,"share_limit_action":"Default","share_limits_mode":"Default"}}`
	offlineCategories500Payload = `{"capA":{"download_path":"/downloads/a_inc","name":"capA","savePath":"/downloads/a"},"capB":{"download_path":false,"name":"capB","savePath":"/downloads/b"},"capC":{"name":"capC","savePath":""}}`
)

// Captured from qBittorrent v5.3.1 /api/v2/sync/maindata: a full update (trimmed to one torrent,
// server_state reduced to a few keys) and the partial update that follows a download limit change.
const (
	offlineSyncFullPayload    = `{"full_update":true,"rid":1,"server_state":{"alltime_dl":169376902,"alltime_ul":7725200,"connection_status":"connected","dht_nodes":108,"dl_info_data":0,"dl_info_speed":0,"dl_rate_limit":0,"queueing":true,"refresh_interval":1500,"up_info_data":0,"up_info_speed":0,"up_rate_limit":0,"use_alt_speed_limits":false},"torrents":{"08ada5a7a6183aae1e09d831df6748d566095a10":{"added_on":1795532260,"amount_left":129302391,"category":"","dl_limit":0,"hash":"08ada5a7a6183aae1e09d831df6748d566095a10","magnet_uri":"magnet:?xt=urn:btih:08ada5a7a6183aae1e09d831df6748d566095a10&dn=Sintel","max_seeding_time":-1,"name":"Sintel","private":false,"seeding_time_limit":-2,"state":"stoppedDL","tags":"","total_size":129302391}},"trackers":{"udp://tracker.opentrackr.org:1337":["08ada5a7a6183aae1e09d831df6748d566095a10"]}}`
	offlineSyncPartialPayload = `{"rid":2,"server_state":{"alltime_dl":169376930,"alltime_ul":7725228},"torrents":{"08ada5a7a6183aae1e09d831df6748d566095a10":{"dl_limit":1048576}}}`
)

// Captured from qBittorrent v5.2.4 /api/v2/sync/maindata: a full update followed by the deltas of a
// category creation, a torrent added then running, a download limit change, a tag, a category set, a stop,
// a category edit, a start, a tag removal and the final deletion (external addresses anonymized).
var offlineSyncSequence524 = []string{
	`{"full_update":true,"rid":2,"server_state":{"alltime_dl":8764,"alltime_ul":12040,"average_time_queue":0,"connection_status":"connected","dht_nodes":128,"dl_info_data":0,"dl_info_speed":0,"dl_rate_limit":0,"free_space_on_disk":15407394816,"global_ratio":"1.37","last_external_address_v4":"203.0.113.7","last_external_address_v6":"","queued_io_jobs":0,"queueing":true,"read_cache_hits":"0","read_cache_overload":"0","refresh_interval":1500,"total_buffers_size":0,"total_peer_connections":0,"total_queued_size":0,"total_wasted_session":0,"up_info_data":0,"up_info_speed":0,"up_rate_limit":0,"use_alt_speed_limits":false,"write_cache_overload":"0"}}`, // full
	`{"categories":{"capcat":{"download_path":null,"inactive_seeding_time_limit":-2,"name":"capcat","ratio_limit":-2,"savePath":"/downloads/capcat","seeding_time_limit":-2,"share_limit_action":"Default"}},"rid":3}`, // catadd
	`{"rid":4,"server_state":{"alltime_ul":12068},"torrents":{"08ada5a7a6183aae1e09d831df6748d566095a10":{"added_on":1795536675,"amount_left":129302391,"auto_tmm":false,"availability":0,"category":"","comment":"WebTorrent <https://webtorrent.io>","completed":0,"completion_on":-1,"connections_count":0,"connections_limit":100,"content_path":"/downloads/temp/Sintel","created_by":"WebTorrent <https://webtorrent.io>","creation_date":1490916637,"dl_limit":0,"dlspeed":0,"download_path":"/downloads/temp","downloaded":0,"downloaded_session":0,"eta":8640000,"f_l_piece_prio":false,"force_start":false,"has_metadata":true,"has_other_announce_error":true,"has_tracker_error":false,"has_tracker_warning":false,"inactive_seeding_time_limit":-2,"infohash_v1":"08ada5a7a6183aae1e09d831df6748d566095a10","infohash_v2":"","last_activity":1795536675,"magnet_uri":"magnet:?xt=urn:btih:08ada5a7a6183aae1e09d831df6748d566095a10&dn=Sintel&xl=129302391&tr=udp%3A%2F%2Ftracker.leechers-paradise.org%3A6969&tr=udp%3A%2F%2Ftracker.coppersurfer.tk%3A6969&tr=udp%3A%2F%2Ftracker.opentrackr.org%3A1337&tr=udp%3A%2F%2Fexplodie.org%3A6969&tr=udp%3A%2F%2Ftracker.empire-js.us%3A1337&tr=wss%3A%2F%2Ftracker.btorrent.xyz&tr=wss%3A%2F%2Ftracker.openwebtorrent.com&tr=wss%3A%2F%2Ftracker.fastcast.nz&ws=https%3A%2F%2Fwebtorrent.io%2Ftorrents%2F","max_inactive_seeding_time":-1,"max_ratio":-1,"max_seeding_time":-1,"name":"Sintel","num_complete":0,"num_incomplete":0,"num_leechs":0,"num_seeds":0,"piece_size":131072,"pieces_have":0,"pieces_num":987,"popularity":0,"priority":1,"private":false,"progress":0,"ratio":0,"ratio_limit":-2,"reannounce":0,"root_path":"/downloads/temp/Sintel","save_path":"/downloads","seeding_time":0,"seeding_time_limit":-2,"seen_complete":-1,"seq_dl":false,"share_limit_action":"Default","size":129302391,"state":"queuedDL","super_seeding":false,"tags":"","time_active":0,"total_size":129302391,"total_wasted":0,"tracker":"udp://tracker.leechers-paradise.org:6969","trackers_count":8,"up_limit":0,"uploaded":0,"uploaded_session":0,"upspeed":0}},"trackers":{"udp://explodie.org:6969":["08ada5a7a6183aae1e09d831df6748d566095a10"],"udp://tracker.coppersurfer.tk:6969":["08ada5a7a6183aae1e09d831df6748d566095a10"],"udp://tracker.empire-js.us:1337":["08ada5a7a6183aae1e09d831df6748d566095a10"],"udp://tracker.leechers-paradise.org:6969":["08ada5a7a6183aae1e09d831df6748d566095a10"],"udp://tracker.opentrackr.org:1337":["08ada5a7a6183aae1e09d831df6748d566095a10"],"wss://tracker.btorrent.xyz":["08ada5a7a6183aae1e09d831df6748d566095a10"],"wss://tracker.fastcast.nz":["08ada5a7a6183aae1e09d831df6748d566095a10"],"wss://tracker.openwebtorrent.com":["08ada5a7a6183aae1e09d831df6748d566095a10"]}}`, // added
	`{"rid":5,"server_state":{"alltime_dl":2213791,"alltime_ul":115549,"average_time_queue":42,"dht_nodes":123,"dl_info_data":2131132,"dl_info_speed":1181546,"global_ratio":"0.05","total_buffers_size":2080768,"total_peer_connections":8},"torrents":{"08ada5a7a6183aae1e09d831df6748d566095a10":{"amount_left":127221623,"availability":7.013999938964844,"completed":2080768,"connections_count":60,"dlspeed":308006,"downloaded":1600495,"downloaded_session":2131132,"eta":1036,"last_activity":1795536679,"num_complete":267,"num_incomplete":68,"num_leechs":1,"num_seeds":7,"pieces_have":14,"progress":0.016092262361954313,"reannounce":14,"seen_complete":1795536678,"state":"downloading","time_active":3,"tracker":"udp://tracker.opentrackr.org:1337"}}}`, // running
	`{"rid":6}`, // dllimit
	`{"rid":7,"server_state":{"alltime_dl":3997678,"alltime_ul":178165,"average_time_queue":46,"dht_nodes":129,"dl_info_data":3856907,"dl_info_speed":1150574,"global_ratio":"0.04","total_buffers_size":3784704,"total_peer_connections":13},"tags":["captag"],"torrents":{"08ada5a7a6183aae1e09d831df6748d566095a10":{"amount_left":125517687,"availability":9.026000022888184,"completed":3784704,"connections_count":95,"dl_limit":1048576,"dlspeed":603849,"downloaded":3835189,"downloaded_session":3856907,"eta":516,"last_activity":1795536680,"num_leechs":4,"num_seeds":9,"pieces_have":26,"progress":0.02927017799694052,"reannounce":13,"seen_complete":1795536680,"tags":"captag","time_active":4}}}`, // tag
	`{"rid":8,"server_state":{"alltime_dl":5723415,"alltime_ul":244699,"average_time_queue":45,"dht_nodes":136,"dl_info_data":5525542,"dl_info_speed":1111293,"total_buffers_size":5423104},"torrents":{"08ada5a7a6183aae1e09d831df6748d566095a10":{"amount_left":123879287,"availability":12.036999702453613,"category":"capcat","completed":5423104,"connections_count":72,"dlspeed":671975,"downloaded":4780616,"downloaded_session":5525542,"eta":376,"last_activity":1795536682,"num_leechs":1,"num_seeds":12,"pieces_have":37,"progress":0.0419412507228888,"reannounce":11,"seen_complete":1795536681,"time_active":6}}}`,                                                                                   // setcat
	`{"rid":9,"server_state":{"alltime_dl":6139855,"alltime_ul":265913,"average_time_queue":46,"dht_nodes":152,"dl_info_data":5928449,"dl_info_speed":269444,"total_buffers_size":0,"total_peer_connections":0,"total_wasted_session":112700},"torrents":{"08ada5a7a6183aae1e09d831df6748d566095a10":{"amount_left":123502455,"availability":0.03799999877810478,"completed":5799936,"connections_count":0,"dlspeed":0,"downloaded":5652668,"downloaded_session":5928449,"eta":8640000,"has_other_announce_error":false,"num_incomplete":67,"num_leechs":0,"num_seeds":0,"pieces_have":38,"progress":0.0448555974498569,"reannounce":0,"seen_complete":1795536682,"state":"stoppedDL","total_wasted":112700}}}`,    // stopped
	`{"categories":{"capcat":{"savePath":"/downloads/capcat2"}},"rid":10,"server_state":{"dht_nodes":151,"dl_info_speed":0}}`, // editcat
	`{"rid":11,"server_state":{"alltime_dl":6366485,"alltime_ul":282523,"average_time_queue":47,"dht_nodes":157,"dl_info_data":6145850,"dl_info_speed":144640,"total_buffers_size":540672,"total_peer_connections":3},"torrents":{"08ada5a7a6183aae1e09d831df6748d566095a10":{"amount_left":123289463,"availability":2.0420000553131104,"completed":6012928,"connections_count":30,"dlspeed":22751,"downloaded":5767335,"downloaded_session":217401,"eta":322,"has_other_announce_error":true,"last_activity":1795536686,"num_incomplete":68,"num_leechs":1,"num_seeds":2,"pieces_have":42,"progress":0.046502836904230176,"reannounce":30,"seen_complete":1795536686,"state":"downloading","total_wasted":0}}}`, // started
	`{"rid":12,"server_state":{"alltime_dl":7529067,"alltime_ul":323966,"average_time_queue":46,"dl_info_data":7271421,"dl_info_speed":750257,"total_buffers_size":2146304,"total_peer_connections":10},"tags_removed":["captag"],"torrents":{"08ada5a7a6183aae1e09d831df6748d566095a10":{"amount_left":122175351,"availability":4.053999900817871,"completed":7127040,"connections_count":60,"dlspeed":139150,"downloaded":6373295,"downloaded_session":1342972,"eta":380,"last_activity":1795536688,"num_leechs":6,"num_seeds":4,"pieces_have":54,"progress":0.055119166357875005,"reannounce":28,"seen_complete":1795536687,"tags":"","time_active":8}}}`,                                                     // untag
	`{"categories_removed":["capcat"],"rid":13,"server_state":{"alltime_dl":9137364,"alltime_ul":393331,"dht_nodes":162,"dl_info_data":8818484,"dl_info_speed":0,"total_buffers_size":0,"total_peer_connections":0,"total_wasted_session":201071},"torrents_removed":["08ada5a7a6183aae1e09d831df6748d566095a10"],"trackers_removed":["udp://tracker.empire-js.us:1337","udp://tracker.leechers-paradise.org:6969","wss://tracker.btorrent.xyz","udp://tracker.opentrackr.org:1337","wss://tracker.openwebtorrent.com","wss://tracker.fastcast.nz","udp://tracker.coppersurfer.tk:6969","udp://explodie.org:6969"]}`,                                                                                             // removed
}

// Captured from qBittorrent v5.0.0 /api/v2/sync/maindata: a full update followed by the deltas of a
// category creation, a torrent added then running, a download limit change, a tag, a category set, a stop,
// a category edit, a start, a tag removal and the final deletion (external addresses anonymized).
var offlineSyncSequence500 = []string{
	`{"full_update":true,"rid":2,"server_state":{"alltime_dl":8176,"alltime_ul":11228,"average_time_queue":0,"connection_status":"connected","dht_nodes":112,"dl_info_data":0,"dl_info_speed":0,"dl_rate_limit":0,"free_space_on_disk":15399747584,"global_ratio":"1.37","queued_io_jobs":0,"queueing":true,"read_cache_hits":"0","read_cache_overload":"0","refresh_interval":1500,"total_buffers_size":0,"total_peer_connections":0,"total_queued_size":0,"total_wasted_session":0,"up_info_data":0,"up_info_speed":0,"up_rate_limit":0,"use_alt_speed_limits":false,"use_subcategories":false,"write_cache_overload":"0"}}`, // full
	`{"categories":{"capcat":{"name":"capcat","savePath":"/downloads/capcat"}},"rid":3}`, // catadd
	`{"rid":4,"torrents":{"08ada5a7a6183aae1e09d831df6748d566095a10":{"added_on":1795536694,"amount_left":129302391,"auto_tmm":false,"availability":0,"category":"","comment":"WebTorrent <https://webtorrent.io>","completed":0,"completion_on":-1,"content_path":"/downloads/Sintel","dl_limit":0,"dlspeed":0,"download_path":"","downloaded":0,"downloaded_session":0,"eta":8640000,"f_l_piece_prio":false,"force_start":false,"has_metadata":true,"inactive_seeding_time_limit":-2,"infohash_v1":"08ada5a7a6183aae1e09d831df6748d566095a10","infohash_v2":"","last_activity":1795536694,"magnet_uri":"magnet:?xt=urn:btih:08ada5a7a6183aae1e09d831df6748d566095a10&dn=Sintel&tr=udp%3A%2F%2Ftracker.leechers-paradise.org%3A6969&tr=udp%3A%2F%2Ftracker.coppersurfer.tk%3A6969&tr=udp%3A%2F%2Ftracker.opentrackr.org%3A1337&tr=udp%3A%2F%2Fexplodie.org%3A6969&tr=udp%3A%2F%2Ftracker.empire-js.us%3A1337&tr=wss%3A%2F%2Ftracker.btorrent.xyz&tr=wss%3A%2F%2Ftracker.openwebtorrent.com&tr=wss%3A%2F%2Ftracker.fastcast.nz&ws=https://webtorrent.io/torrents/","max_inactive_seeding_time":-1,"max_ratio":-1,"max_seeding_time":-1,"name":"Sintel","num_complete":0,"num_incomplete":0,"num_leechs":0,"num_seeds":0,"popularity":0,"priority":1,"private":false,"progress":0,"ratio":0,"ratio_limit":-2,"reannounce":0,"root_path":"/downloads/Sintel","save_path":"/downloads","seeding_time":0,"seeding_time_limit":-2,"seen_complete":-1,"seq_dl":false,"size":129302391,"state":"queuedDL","super_seeding":false,"tags":"","time_active":0,"total_size":129302391,"tracker":"","trackers_count":8,"up_limit":0,"uploaded":0,"uploaded_session":0,"upspeed":0}},"trackers":{"udp://explodie.org:6969":["08ada5a7a6183aae1e09d831df6748d566095a10"],"udp://tracker.coppersurfer.tk:6969":["08ada5a7a6183aae1e09d831df6748d566095a10"],"udp://tracker.empire-js.us:1337":["08ada5a7a6183aae1e09d831df6748d566095a10"],"udp://tracker.leechers-paradise.org:6969":["08ada5a7a6183aae1e09d831df6748d566095a10"],"udp://tracker.opentrackr.org:1337":["08ada5a7a6183aae1e09d831df6748d566095a10"],"wss://tracker.btorrent.xyz":["08ada5a7a6183aae1e09d831df6748d566095a10"],"wss://tracker.fastcast.nz":["08ada5a7a6183aae1e09d831df6748d566095a10"],"wss://tracker.openwebtorrent.com":["08ada5a7a6183aae1e09d831df6748d566095a10"]}}`, // added
	`{"rid":5,"server_state":{"alltime_dl":4161865,"alltime_ul":172583,"average_time_queue":32,"dht_nodes":188,"dl_info_data":4018309,"dl_info_speed":1975813,"global_ratio":"0.04","total_buffers_size":3981312,"total_peer_connections":12},"torrents":{"08ada5a7a6183aae1e09d831df6748d566095a10":{"amount_left":125321079,"availability":6.026000022888184,"completed":3981312,"dlspeed":613336,"downloaded":3318022,"downloaded_session":4018309,"eta":612,"last_activity":1795536698,"num_complete":267,"num_incomplete":68,"num_leechs":6,"num_seeds":6,"progress":0.030790706724054314,"reannounce":14,"seen_complete":1795536697,"state":"downloading","time_active":3,"tracker":"udp://tracker.opentrackr.org:1337"}}}`, // running
	`{"rid":6}`, // dllimit
	`{"rid":7,"server_state":{"alltime_dl":7723060,"alltime_ul":301885,"average_time_queue":36,"dht_nodes":205,"dl_info_data":7463880,"dl_info_speed":2295357,"global_ratio":"0.03","total_buffers_size":7405568,"total_peer_connections":14},"tags":["captag"],"torrents":{"08ada5a7a6183aae1e09d831df6748d566095a10":{"amount_left":121896823,"availability":9.053999900817871,"completed":7405568,"dl_limit":1048576,"dlspeed":884447,"downloaded":5286920,"downloaded_session":7463880,"eta":325,"last_activity":1795536699,"num_leechs":5,"num_seeds":9,"progress":0.05727324872128621,"reannounce":13,"seen_complete":1795536698,"tags":"captag","time_active":4}}}`, // tag
	`{"rid":8,"server_state":{"alltime_dl":9816976,"alltime_ul":385999,"average_time_queue":37,"dht_nodes":217,"dl_info_data":9483783,"dl_info_speed":1347700,"total_buffers_size":9388032,"total_peer_connections":16},"torrents":{"08ada5a7a6183aae1e09d831df6748d566095a10":{"amount_left":119914359,"availability":14.069000244140625,"category":"capcat","completed":9388032,"dlspeed":1282906,"downloaded":9335508,"downloaded_session":9483783,"eta":215,"last_activity":1795536701,"num_leechs":2,"num_seeds":14,"progress":0.07260524671968363,"reannounce":11,"seen_complete":1795536700,"time_active":6}}}`,                                                     // setcat
	`{"rid":9,"server_state":{"alltime_dl":10394818,"alltime_ul":406564,"average_time_queue":38,"dht_nodes":215,"dl_info_data":10042939,"dl_info_speed":372838,"total_buffers_size":0,"total_peer_connections":0,"total_wasted_session":82039},"torrents":{"08ada5a7a6183aae1e09d831df6748d566095a10":{"amount_left":119357303,"availability":0.07199999690055847,"completed":9945088,"dlspeed":0,"downloaded":10010184,"downloaded_session":10042939,"eta":8640000,"num_incomplete":67,"num_leechs":0,"num_seeds":0,"progress":0.07691341144650604,"reannounce":0,"seen_complete":1795536701,"state":"stoppedDL"}}}`,                                                      // stopped
	`{"categories":{"capcat":{"savePath":"/downloads/capcat2"}},"rid":10,"server_state":{"alltime_dl":10395742,"alltime_ul":417540,"dht_nodes":219,"dl_info_speed":0,"global_ratio":"0.04"},"torrents":{"08ada5a7a6183aae1e09d831df6748d566095a10":{}}}`,                                                                                                                                                                                                                                                                                                                                                                                       // editcat
	`{"rid":11,"server_state":{"alltime_dl":10528963,"alltime_ul":430276,"dht_nodes":224,"dl_info_data":10170083,"dl_info_speed":84751,"total_buffers_size":163840,"total_peer_connections":3},"torrents":{"08ada5a7a6183aae1e09d831df6748d566095a10":{"amount_left":119258999,"availability":2.072999954223633,"completed":10043392,"downloaded_session":127144,"eta":187,"last_activity":1795536705,"num_incomplete":68,"num_leechs":1,"num_seeds":2,"progress":0.07767367581006294,"reannounce":55,"state":"stalledDL"}}}`,                                                                                                                  // started
	`{"rid":12,"server_state":{"alltime_dl":10701561,"alltime_ul":438782,"dl_info_data":10336218,"dl_info_speed":110821,"total_buffers_size":491520,"total_peer_connections":10},"tags_removed":["captag"],"torrents":{"08ada5a7a6183aae1e09d831df6748d566095a10":{"amount_left":119078775,"availability":3.075000047683716,"completed":10223616,"dlspeed":52141,"downloaded":10300112,"downloaded_session":293279,"eta":242,"last_activity":1795536707,"num_leechs":7,"num_seeds":3,"progress":0.07906749380991725,"reannounce":28,"seen_complete":1795536706,"state":"downloading","tags":"","time_active":8}}}`,                             // untag
	`{"categories_removed":["capcat"],"rid":13,"server_state":{"alltime_dl":12977483,"alltime_ul":523969,"average_time_queue":42,"dht_nodes":223,"dl_info_data":12534958,"dl_info_speed":0,"total_buffers_size":0,"total_peer_connections":0,"total_wasted_session":181994},"torrents_removed":["08ada5a7a6183aae1e09d831df6748d566095a10"],"trackers_removed":["udp://tracker.coppersurfer.tk:6969","wss://tracker.fastcast.nz","udp://tracker.opentrackr.org:1337","udp://tracker.empire-js.us:1337","wss://tracker.openwebtorrent.com","udp://explodie.org:6969","wss://tracker.btorrent.xyz","udp://tracker.leechers-paradise.org:6969"]}`, // removed
}

// Derived from a qBittorrent v5.2.4 /api/v2/sync/torrentPeers capture (trimmed to 3 peers, addresses
// anonymized): a full update, then the delta changing 2 peers, adding 1 and removing 1.
var offlinePeersSequence524 = []string{
	`{"full_update":true,"peers":{"198.51.100.10:57797":{"client":"","connection":"μTP","country":"United States","country_code":"us","dl_speed":0,"downloaded":0,"files":"","flags":"P","flags_desc":"P = μTP","host_name":"","ip":"198.51.100.10","peer_id_client":"","port":57797,"progress":0,"relevance":0,"up_speed":0,"uploaded":0},"198.51.100.11:59592":{"client":"qBittorrent/5.2.4","connection":"μTP","country":"Sweden","country_code":"se","dl_speed":235540,"downloaded":1473992,"files":"Sintel/Sintel.mp4","flags":"D P","flags_desc":"D = Interested (local) and unchoked (peer)\nP = μTP","host_name":"","ip":"198.51.100.11","peer_id_client":"-qB5240-","port":59592,"progress":1,"relevance":1,"up_speed":0,"uploaded":0},"198.51.100.12:6881":{"client":"","connection":"μTP","country":"Canada","country_code":"ca","dl_speed":0,"downloaded":0,"files":"","flags":"P","flags_desc":"P = μTP","host_name":"","ip":"198.51.100.12","peer_id_client":"","port":6881,"progress":0,"relevance":0,"up_speed":0,"uploaded":0}},"rid":1,"show_flags":true}`,
	`{"peers":{"198.51.100.10:57797":{"client":"Deluge/2.2.0 libtorrent/2.0.10.0","dl_speed":36021,"downloaded":278354,"files":"Sintel/Sintel.mp4","flags":"D P","flags_desc":"D = Interested (local) and unchoked (peer)\nP = μTP","peer_id_client":"-DE220s-","progress":1,"relevance":1},"198.51.100.11:59592":{"dl_speed":137349},"198.51.100.13:51413":{"client":"","connection":"μTP","country":"South Africa","country_code":"za","dl_speed":0,"downloaded":0,"files":"","flags":"H X P","flags_desc":"H = Peer from DHT\nX = Peer from PEX\nP = μTP","host_name":"","ip":"198.51.100.13","peer_id_client":"","port":51413,"progress":0,"relevance":0,"up_speed":0,"uploaded":0}},"peers_removed":["198.51.100.12:6881"],"rid":2}`,
}

// Captured from qBittorrent v5.3.1 /api/v2/torrents/info?includeFiles=true&includeTrackers=true (files and
// trackers trimmed to 2 entries).
const offlineTorrentInfoDetails531Payload = `{"added_on":1795539922,"amount_left":129302391,"auto_tmm":false,"availability":0,"category":"","comment":"WebTorrent <https://webtorrent.io>","completed":0,"completion_on":-1,"connections_count":0,"connections_limit":100,"content_path":"/downloads/temp/Sintel","created_by":"WebTorrent <https://webtorrent.io>","creation_date":1490916637,"dl_limit":0,"dlspeed":0,"download_path":"/downloads/temp","downloaded":0,"downloaded_session":0,"eta":8640000,"f_l_piece_prio":false,"files":[{"availability":0,"index":0,"name":"Sintel/Sintel.de.srt","piece_range":[0,0],"priority":1,"progress":0,"size":1652},{"availability":0,"index":1,"name":"Sintel/Sintel.en.srt","piece_range":[0,0],"priority":1,"progress":0,"size":1514}],"force_start":false,"has_metadata":true,"hash":"08ada5a7a6183aae1e09d831df6748d566095a10","inactive_seeding_time_limit":-2,"infohash_v1":"08ada5a7a6183aae1e09d831df6748d566095a10","infohash_v2":"","last_activity":1795539922,"magnet_uri":"magnet:?xt=urn:btih:08ada5a7a6183aae1e09d831df6748d566095a10&dn=Sintel&xl=129302391&tr=udp%3A%2F%2Ftracker.leechers-paradise.org%3A6969&tr=udp%3A%2F%2Ftracker.coppersurfer.tk%3A6969&tr=udp%3A%2F%2Ftracker.opentrackr.org%3A1337&tr=udp%3A%2F%2Fexplodie.org%3A6969&tr=udp%3A%2F%2Ftracker.empire-js.us%3A1337&tr=wss%3A%2F%2Ftracker.btorrent.xyz&tr=wss%3A%2F%2Ftracker.openwebtorrent.com&tr=wss%3A%2F%2Ftracker.fastcast.nz&ws=https%3A%2F%2Fwebtorrent.io%2Ftorrents%2F","max_inactive_seeding_time":-1,"max_ratio":-1,"max_seeding_time":-1,"name":"Sintel","num_complete":0,"num_incomplete":0,"num_leechs":0,"num_seeds":0,"piece_size":131072,"pieces_have":0,"pieces_num":987,"popularity":0,"priority":1,"private":false,"progress":0,"ratio":0,"ratio_limit":-2,"reannounce":0,"root_path":"/downloads/temp/Sintel","save_path":"/downloads","seeding_time":0,"seeding_time_limit":-2,"seen_complete":-1,"seq_dl":false,"share_limit_action":"Default","share_limits_mode":"Default","size":129302391,"state":"stoppedDL","super_seeding":false,"tags":"","time_active":0,"total_size":129302391,"total_wasted":0,"tracker":"udp://tracker.leechers-paradise.org:6969","trackers":[{"endpoints":[],"min_announce":0,"msg":"","next_announce":0,"num_downloaded":-1,"num_leeches":-1,"num_peers":-1,"num_seeds":-1,"status":1,"tier":0,"updating":false,"url":"udp://tracker.leechers-paradise.org:6969"},{"endpoints":[],"min_announce":0,"msg":"","next_announce":0,"num_downloaded":-1,"num_leeches":-1,"num_peers":-1,"num_seeds":-1,"status":1,"tier":1,"updating":false,"url":"udp://tracker.coppersurfer.tk:6969"}],"trackers_count":8,"up_limit":0,"uploaded":0,"uploaded_session":0,"upspeed":0}`

// Captured from qBittorrent v5.1.2 /api/v2/torrents/info?includeTrackers=true: the trackers, without announce
// times nor endpoints (trimmed to 2 entries).
const offlineTorrentTrackers512Payload = `[{"msg":"","num_downloaded":-1,"num_leeches":-1,"num_peers":-1,"num_seeds":-1,"status":1,"tier":0,"url":"udp://tracker.leechers-paradise.org:6969"},{"msg":"","num_downloaded":-1,"num_leeches":-1,"num_peers":-1,"num_seeds":-1,"status":1,"tier":1,"url":"udp://tracker.coppersurfer.tk:6969"}]`

// Captured from qBittorrent v5.3.1 /api/v2/torrents/parseMetadata (sintel.torrent, excluded file names "*.srt").
const offlineParseMetadata531Payload = `[{"comment":"WebTorrent <https://webtorrent.io>","created_by":"WebTorrent <https://webtorrent.io>","creation_date":1490916637,"hash":"08ada5a7a6183aae1e09d831df6748d566095a10","info":{"files":[{"length":1652,"path":"Sintel/Sintel.de.srt","priority":0},{"length":1514,"path":"Sintel/Sintel.en.srt","priority":0},{"length":1554,"path":"Sintel/Sintel.es.srt","priority":0},{"length":1618,"path":"Sintel/Sintel.fr.srt","priority":0},{"length":1546,"path":"Sintel/Sintel.it.srt","priority":0},{"length":129241752,"path":"Sintel/Sintel.mp4","priority":1},{"length":1537,"path":"Sintel/Sintel.nl.srt","priority":0},{"length":1536,"path":"Sintel/Sintel.pl.srt","priority":0},{"length":1551,"path":"Sintel/Sintel.pt.srt","priority":0},{"length":2016,"path":"Sintel/Sintel.ru.srt","priority":0},{"length":46115,"path":"Sintel/poster.jpg","priority":1}],"length":129302391,"name":"Sintel","piece_length":131072,"pieces_num":987,"private":false},"infohash_v1":"08ada5a7a6183aae1e09d831df6748d566095a10","infohash_v2":"","trackers":[{"tier":0,"url":"udp://tracker.leechers-paradise.org:6969"},{"tier":1,"url":"udp://tracker.coppersurfer.tk:6969"},{"tier":2,"url":"udp://tracker.opentrackr.org:1337"},{"tier":3,"url":"udp://explodie.org:6969"},{"tier":4,"url":"udp://tracker.empire-js.us:1337"},{"tier":5,"url":"wss://tracker.btorrent.xyz"},{"tier":6,"url":"wss://tracker.openwebtorrent.com"},{"tier":7,"url":"wss://tracker.fastcast.nz"}],"webseeds":["https://webtorrent.io/torrents/"]}]`

// Captured from qBittorrent v5.3.1 /api/v2/torrents/fetchMetadata: the metadata of a magnet URI retrieved from
// peers (unknown creation date, no tracker), the 202 answer while it is being retrieved, and the 202 answer
// for an http(s) URL still being downloaded.
const (
	offlineFetchMetadata531Payload = `{"comment":"","created_by":"","creation_date":-1,"hash":"dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c","info":{"files":[{"length":140,"path":"Big Buck Bunny/Big Buck Bunny.en.srt"},{"length":276134947,"path":"Big Buck Bunny/Big Buck Bunny.mp4"},{"length":310380,"path":"Big Buck Bunny/poster.jpg"}],"length":276445467,"name":"Big Buck Bunny","piece_length":262144,"pieces_num":1055,"private":false},"infohash_v1":"dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c","infohash_v2":"","trackers":[],"webseeds":[]}`
	offlineFetchPending531Payload  = `{"hash":"dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c","infohash_v1":"dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c","infohash_v2":""}`
	offlineFetchPendingURLPayload  = `{}`
)

// encodedKeys marshals value and decodes it back as a generic map, to check the wire representation.
func encodedKeys(t *testing.T, value any) (raw map[string]any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encoding %T: %v", value, err)
	}
	if err = json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("decoding encoded %T as a map: %v", value, err)
	}
	return
}

// compareWireMaps compares an encoded value with the payload the server sent: null values the server sent
// may be omitted (null and absent are the same for the delta types) and magnet URIs are only compared
// after url.URL normalization.
func compareWireMaps(t *testing.T, label string, encoded, sent map[string]any) {
	t.Helper()
	for key, want := range sent {
		got, found := encoded[key]
		switch {
		case !found && want == nil:
		case want == nil && got == "" && (key == "country" || key == "country_code"): // null: cleared (encoded empty)
		case !found:
			t.Errorf("%s: key %q not encoded back (server sent %v)", label, key, want)
		case key == "magnet_uri":
			if wantURL, err := url.Parse(want.(string)); err != nil || got != wantURL.String() {
				t.Errorf("%s: magnet_uri encoded as %v, server sent %v", label, got, want)
			}
		default:
			wantMap, wantIsMap := want.(map[string]any)
			gotMap, gotIsMap := got.(map[string]any)
			if wantIsMap && gotIsMap {
				compareWireMaps(t, label+"."+key, gotMap, wantMap)
			} else if !reflect.DeepEqual(got, want) {
				t.Errorf("%s: key %q encoded as %v, server sent %v", label, key, got, want)
			}
		}
	}
	for key, value := range encoded {
		if _, found := sent[key]; !found {
			t.Errorf("%s: key %q encoded (%v) but not sent by the server", label, key, value)
		}
	}
}

// fillNonZero sets every field of a struct to a distinct non zero value (values chosen to survive the wire
// conversions: whole minutes, whole bytes, whole seconds).
func fillNonZero(t *testing.T, value reflect.Value) {
	t.Helper()
	for i := 0; i < value.NumField(); i++ {
		field := value.Field(i)
		switch field.Interface().(type) {
		case time.Time:
			field.Set(reflect.ValueOf(time.Unix(int64(1700000000+i), 0)))
		case time.Duration:
			field.Set(reflect.ValueOf(time.Duration(i+1) * time.Minute))
		case Speed:
			field.Set(reflect.ValueOf(SpeedFromBytes(int64(1024 * (i + 1)))))
		case cunits.Bits:
			field.Set(reflect.ValueOf(cunits.ImportInBytes(float64(1024 * (i + 1)))))
		case *url.URL:
			magnet, _ := url.Parse(fmt.Sprintf("magnet:?xt=urn:btih:%040d", i))
			field.Set(reflect.ValueOf(magnet))
		case *bool:
			field.Set(reflect.ValueOf(Bool(true)))
		case CategoryDownloadPath:
			field.Set(reflect.ValueOf(CategoryDownloadPath{Enabled: Bool(true), Path: fmt.Sprintf("/inc%d", i)}))
		case []string:
			field.Set(reflect.ValueOf([]string{fmt.Sprintf("a%d", i), fmt.Sprintf("b%d", i)}))
		case []TorrentContent:
			field.Set(reflect.ValueOf([]TorrentContent{{Index: i, Name: fmt.Sprintf("f%d", i), Size: cunits.ImportInBytes(1024), Progress: 0.5,
				Priority: FilePriorityHigh, PieceRange: []int{0, 1}, Availability: 1.5}}))
		case []TorrentTracker:
			field.Set(reflect.ValueOf([]TorrentTracker{{URL: fmt.Sprintf("udp://t%d:1337", i), Status: TorrentTrackerWorking, Tier: 1,
				NextAnnounce: time.Unix(int64(1700000000+i), 0), Endpoints: []TorrentTrackerEndpoint{{Name: "e", Status: TorrentTrackerWorking, BitTorrentVersion: 1}}}}))
		default:
			switch field.Kind() {
			case reflect.Bool:
				field.SetBool(true)
			case reflect.Int, reflect.Int64:
				field.SetInt(int64(i + 1))
			case reflect.Float64:
				field.SetFloat(float64(i) + 0.5)
			case reflect.String:
				field.SetString(fmt.Sprintf("s%d", i))
			default:
				t.Fatalf("fillNonZero: unsupported field %s (%v)", value.Type().Field(i).Name, field.Type())
			}
		}
	}
}

func TestOffline(t *testing.T) {
	t.Run("torrent_list_real_payload", func(t *testing.T) {
		var list []TorrentInfo
		if err := json.Unmarshal([]byte(offlineTorrentListPayload), &list); err != nil {
			t.Fatalf("decoding torrent list: %v", err)
		}
		if len(list) != 2 {
			t.Fatalf("expected 2 torrents, got %d", len(list))
		}
		sintel, magnet := list[0], list[1]
		if sintel.State != TorrentStateStoppedDownloading || magnet.State != TorrentStateStoppedDownloading {
			t.Errorf("unexpected states: %q %q", sintel.State, magnet.State)
		}
		// W6: share limits are minutes on the wire
		if sintel.SeedingTimeLimit != 90*time.Minute || sintel.MaxSeedingTime != 90*time.Minute {
			t.Errorf("seeding time limits: got %v / %v, want 1h30m", sintel.SeedingTimeLimit, sintel.MaxSeedingTime)
		}
		if sintel.InactiveSeedingTimeLimit != 30*time.Minute || sintel.MaxInactiveSeedingTime != 30*time.Minute {
			t.Errorf("inactive seeding time limits: got %v / %v, want 30m", sintel.InactiveSeedingTimeLimit, sintel.MaxInactiveSeedingTime)
		}
		if magnet.SeedingTimeLimit != GlobalSeedingTimeLimit || magnet.InactiveSeedingTimeLimit != GlobalSeedingTimeLimit ||
			magnet.MaxSeedingTime != NoSeedingTimeLimit || magnet.RatioLimit != GlobalRatioLimit || magnet.MaxRatio != NoRatioLimit {
			t.Errorf("sentinel limits: got %v / %v / %v / %v / %v", magnet.SeedingTimeLimit, magnet.InactiveSeedingTimeLimit, magnet.MaxSeedingTime, magnet.RatioLimit, magnet.MaxRatio)
		}
		if sintel.ETA != InfiniteETA {
			t.Errorf("ETA: got %v", sintel.ETA)
		}
		// W4: `private` key, null when metadata is missing
		if sintel.Private || magnet.Private {
			t.Errorf("private: got %v / %v, want false / false", sintel.Private, magnet.Private)
		}
		if sintel.MagnetURI == nil || sintel.MagnetURI.Query().Get("dn") != "Sintel" {
			t.Errorf("magnet URI not decoded: %v", sintel.MagnetURI)
		}
		// keys present since v5.0
		if !sintel.HasMetadata || magnet.HasMetadata || sintel.InfohashV1 != sintel.Hash || sintel.RootPath != "/downloads/Sintel" ||
			sintel.TrackersCount != 8 || sintel.Comment != "WebTorrent <https://webtorrent.io>" {
			t.Errorf("v5.0 keys not decoded: %+v", sintel)
		}
		// keys absent on v5.0 stay zero
		if sintel.ShareLimitAction != "" || sintel.ShareLimitsMode != "" || sintel.PieceSize != 0 || !sintel.CreationDate.IsZero() {
			t.Errorf("keys absent on v5.0 should stay zero: %+v", sintel)
		}
		// round trip: marshal then unmarshal must give back the same values
		data, err := json.Marshal(list)
		if err != nil {
			t.Fatalf("encoding torrent list: %v", err)
		}
		var raw []map[string]any
		if err = json.Unmarshal(data, &raw); err != nil {
			t.Fatalf("decoding encoded list as maps: %v", err)
		}
		for key, want := range map[string]float64{
			"seeding_time_limit":          90,
			"max_seeding_time":            90,
			"inactive_seeding_time_limit": 30,
			"max_inactive_seeding_time":   30,
			"eta":                         8640000,
		} {
			if got, _ := raw[0][key].(float64); got != want {
				t.Errorf("encoded %s: got %v, want %v", key, raw[0][key], want)
			}
		}
		if got, isBool := raw[0]["private"].(bool); !isBool || got {
			t.Errorf("encoded private: got %v", raw[0]["private"])
		}
		if _, hasLegacy := raw[0]["is_private"]; hasLegacy {
			t.Error("encoded torrent infos should not contain is_private")
		}
		var back []TorrentInfo
		if err = json.Unmarshal(data, &back); err != nil {
			t.Fatalf("decoding encoded list: %v", err)
		}
		if back[0].SeedingTimeLimit != sintel.SeedingTimeLimit || back[0].InactiveSeedingTimeLimit != sintel.InactiveSeedingTimeLimit ||
			back[0].MagnetURI.String() != sintel.MagnetURI.String() || back[0].AddedOn != sintel.AddedOn ||
			back[1].CompletionOn != magnet.CompletionOn || back[1].DownloadSpeedLimit != magnet.DownloadSpeedLimit || back[1].TotalSize != magnet.TotalSize {
			t.Errorf("round trip mismatch: %+v vs %+v", back, list)
		}
	})

	t.Run("torrent_info_531_new_keys", func(t *testing.T) {
		var ti TorrentInfo
		if err := json.Unmarshal([]byte(offlineTorrentInfo531Payload), &ti); err != nil {
			t.Fatalf("decoding torrent infos: %v", err)
		}
		if ti.ConnectionsLimit != 100 || ti.ConnectionsCount != 0 || ti.CreatedBy != "WebTorrent <https://webtorrent.io>" ||
			ti.CreationDate != time.Unix(1490916637, 0) || ti.DownloadPath != "/downloads/temp" || !ti.HasMetadata ||
			ti.InfohashV1 != ti.Hash || ti.InfohashV2 != "" || ti.PieceSize.Bytes() != 131072 || ti.PiecesNum != 987 || ti.PiecesHave != 0 ||
			ti.RootPath != "/downloads/temp/Sintel" || ti.ShareLimitAction != ShareLimitActionDefault || ti.ShareLimitsMode != ShareLimitsModeDefault ||
			ti.TotalWasted != 0 || ti.TrackersCount != 8 || ti.Comment == "" || ti.Popularity != 0 {
			t.Errorf("v5.3.1 keys not decoded: %+v", ti)
		}
		raw := encodedKeys(t, ti)
		var payload map[string]any
		if err := json.Unmarshal([]byte(offlineTorrentInfo531Payload), &payload); err != nil {
			t.Fatalf("decoding payload as a map: %v", err)
		}
		// every key the server sends is encoded back with the same value
		for key, want := range payload {
			got, found := raw[key]
			if !found {
				t.Errorf("key %q not encoded back", key)
				continue
			}
			if key == "magnet_uri" {
				continue // url.URL normalizes the query escaping
			}
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("key %q: encoded %v, server sent %v", key, got, want)
			}
		}
	})

	t.Run("torrent_info_sentinels", func(t *testing.T) {
		for _, tc := range []struct {
			payload string
			check   func(ti TorrentInfo) bool
		}{
			{`{"completion_on":-1,"seen_complete":-1,"creation_date":-1}`, func(ti TorrentInfo) bool {
				return ti.CompletionOn.IsZero() && ti.SeenComplete.IsZero() && ti.CreationDate.IsZero()
			}},
			{`{"completion_on":0,"seen_complete":0,"last_activity":0}`, func(ti TorrentInfo) bool {
				return ti.CompletionOn.IsZero() && ti.SeenComplete.IsZero() && ti.LastActivity.IsZero()
			}},
			{`{"completion_on":1700000000}`, func(ti TorrentInfo) bool { return ti.CompletionOn.Equal(time.Unix(1700000000, 0)) }},
			{`{"size":-1,"total_size":-1,"piece_size":-1,"amount_left":-1}`, func(ti TorrentInfo) bool {
				return ti.Size == 0 && ti.TotalSize == 0 && ti.PieceSize == 0 && ti.AmountLeft == 0
			}},
			{`{"dl_limit":0,"up_limit":0}`, func(ti TorrentInfo) bool {
				return ti.DownloadSpeedLimit.IsUnlimited() && ti.UploadSpeedLimit.IsUnlimited()
			}},
			{`{"dl_limit":-1,"up_limit":-1}`, func(ti TorrentInfo) bool {
				return ti.DownloadSpeedLimit.IsUnlimited() && ti.UploadSpeedLimit.IsUnlimited()
			}},
			{`{"dl_limit":1024}`, func(ti TorrentInfo) bool {
				return !ti.DownloadSpeedLimit.IsUnlimited() && ti.DownloadSpeedLimit.Bytes() == 1024
			}},
			{`{"dlspeed":0,"upspeed":-1}`, func(ti TorrentInfo) bool {
				return !ti.DownloadSpeed.IsUnlimited() && ti.DownloadSpeed.Bytes() == 0 && !ti.UploadSpeed.IsUnlimited() && ti.UploadSpeed.Bytes() == 0
			}},
			{`{"eta":8640000}`, func(ti TorrentInfo) bool { return ti.ETA == InfiniteETA }},
			{`{"ratio_limit":-1,"seeding_time_limit":-1,"inactive_seeding_time_limit":-1}`, func(ti TorrentInfo) bool {
				return ti.RatioLimit == NoRatioLimit && ti.SeedingTimeLimit == NoSeedingTimeLimit && ti.InactiveSeedingTimeLimit == NoSeedingTimeLimit
			}},
			{`{"ratio_limit":-2,"seeding_time_limit":-2,"inactive_seeding_time_limit":-2}`, func(ti TorrentInfo) bool {
				return ti.RatioLimit == GlobalRatioLimit && ti.SeedingTimeLimit == GlobalSeedingTimeLimit && ti.InactiveSeedingTimeLimit == GlobalSeedingTimeLimit
			}},
		} {
			var ti TorrentInfo
			if err := json.Unmarshal([]byte(tc.payload), &ti); err != nil {
				t.Fatalf("decoding %s: %v", tc.payload, err)
			}
			if !tc.check(ti) {
				t.Errorf("%s: unexpected decoding %+v", tc.payload, ti)
			}
		}
		// zero values are encoded as the server sends them
		raw := encodedKeys(t, TorrentInfo{})
		for key, want := range map[string]float64{
			"completion_on": -1, "seen_complete": -1, "creation_date": -1, "added_on": -1,
			"dl_limit": 0, "up_limit": 0, "dlspeed": 0, "size": 0, "total_size": 0,
		} {
			if got, _ := raw[key].(float64); got != want {
				t.Errorf("zero TorrentInfo: encoded %s = %v, want %v", key, raw[key], want)
			}
		}
		raw = encodedKeys(t, TorrentInfo{DownloadSpeedLimit: UnlimitedSpeedLimit(), UploadSpeedLimit: SpeedFromBytes(2048)})
		if raw["dl_limit"] != float64(0) || raw["up_limit"] != float64(2048) {
			t.Errorf("speed limits encoding: dl_limit=%v up_limit=%v", raw["dl_limit"], raw["up_limit"])
		}
	})

	t.Run("private_key_precedence", func(t *testing.T) {
		for _, tc := range []struct {
			payload string
			want    bool
		}{
			{`{"private":true}`, true},
			{`{"private":false,"is_private":true}`, false},
			{`{"private":null}`, false},
			{`{"private":null,"is_private":true}`, true},
			{`{"is_private":true}`, true},
			{`{"isPrivate":true}`, true},
			{`{}`, false},
		} {
			var ti TorrentInfo
			if err := json.Unmarshal([]byte(tc.payload), &ti); err != nil {
				t.Fatalf("decoding %s as TorrentInfo: %v", tc.payload, err)
			}
			if ti.Private != tc.want {
				t.Errorf("TorrentInfo %s: got %v, want %v", tc.payload, ti.Private, tc.want)
			}
			var tgp TorrentGenericProperties
			if err := json.Unmarshal([]byte(tc.payload), &tgp); err != nil {
				t.Fatalf("decoding %s as TorrentGenericProperties: %v", tc.payload, err)
			}
			if tgp.Private != tc.want {
				t.Errorf("TorrentGenericProperties %s: got %v, want %v", tc.payload, tgp.Private, tc.want)
			}
		}
	})

	t.Run("properties_real_payloads", func(t *testing.T) {
		var props TorrentGenericProperties
		if err := json.Unmarshal([]byte(offlinePropertiesNoMetadataPayload), &props); err != nil {
			t.Fatalf("decoding properties: %v", err)
		}
		if props.Private {
			t.Error("private: got true, want false")
		}
		if props.SavePath != "/downloads" || props.ConnectionsLimit != 100 {
			t.Errorf("unexpected properties: %+v", props)
		}
		// sentinels of a magnet without metadata
		if !props.CreationDate.IsZero() || !props.CompletionDate.IsZero() || !props.LastSeen.IsZero() {
			t.Errorf("never/unknown timestamps should be zero: %v / %v / %v", props.CreationDate, props.CompletionDate, props.LastSeen)
		}
		if props.PieceSize != 0 || props.TotalSize != 0 || props.PiecesNum != -1 {
			t.Errorf("metadata-less sizes: piece_size=%v total_size=%v pieces_num=%d", props.PieceSize, props.TotalSize, props.PiecesNum)
		}
		if !props.DownloadLimit.IsUnlimited() || !props.UploadLimit.IsUnlimited() {
			t.Errorf("limits of -1 should be unlimited: %v / %v", props.DownloadLimit, props.UploadLimit)
		}
		if props.DownloadSpeedAverage.IsUnlimited() || props.DownloadSpeedAverage.Bytes() != 0 || props.UploadSpeedAverage.IsUnlimited() || props.UploadSpeedAverage.Bytes() != 0 {
			t.Errorf("average speeds of -1 should be 0, not unlimited: %v / %v", props.DownloadSpeedAverage, props.UploadSpeedAverage)
		}
		if props.ETA != InfiniteETA {
			t.Errorf("ETA: got %v", props.ETA)
		}
		// keys not in the wiki
		if props.Hash != "dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c" || props.Name != "Big Buck Bunny" || props.InfohashV1 != props.Hash ||
			props.HasMetadata || props.DownloadPath != "/downloads/temp" {
			t.Errorf("undocumented properties not decoded: %+v", props)
		}
		raw := encodedKeys(t, props)
		for key, want := range map[string]any{
			"private": false, "addition_date": float64(1795532264), "completion_date": float64(-1), "creation_date": float64(-1),
			"last_seen": float64(-1), "dl_limit": float64(-1), "up_limit": float64(-1), "dl_speed_avg": float64(0),
			"piece_size": float64(0), "pieces_num": float64(-1), "eta": float64(8640000),
		} {
			if raw[key] != want {
				t.Errorf("encoded %s: got %v, want %v", key, raw[key], want)
			}
		}
		// torrent with metadata and a download limit
		if err := json.Unmarshal([]byte(offlinePropertiesPayload), &props); err != nil {
			t.Fatalf("decoding properties: %v", err)
		}
		if props.DownloadLimit.IsUnlimited() || props.DownloadLimit.Bytes() != 1048576 || !props.UploadLimit.IsUnlimited() ||
			props.PieceSize.Bytes() != 131072 || props.TotalSize.Bytes() != 129302391 || props.CreationDate != time.Unix(1490916637, 0) || !props.HasMetadata {
			t.Errorf("unexpected properties: %+v", props)
		}
	})

	t.Run("trackers_real_payloads", func(t *testing.T) {
		var trackers []TorrentTracker
		if err := json.Unmarshal([]byte(offlineTrackersPayload), &trackers); err != nil {
			t.Fatalf("decoding trackers: %v", err)
		}
		if len(trackers) != 5 {
			t.Fatalf("expected 5 trackers, got %d", len(trackers))
		}
		// pseudo-entries are not URLs: kept verbatim
		for i, want := range []string{TorrentTrackerDHT, TorrentTrackerPeX, TorrentTrackerLSD} {
			if trackers[i].URL != want || trackers[i].Tier != -1 || trackers[i].Endpoints != nil || !trackers[i].NextAnnounce.IsZero() {
				t.Errorf("pseudo tracker #%d: %+v", i, trackers[i])
			}
		}
		if trackers[2].Status != TorrentTrackerDisabled {
			t.Errorf("LSD status: got %v", trackers[2].Status)
		}
		notContacted := trackers[3]
		if notContacted.Status != TorrentTrackerNotContacted || notContacted.Endpoints == nil || len(notContacted.Endpoints) != 0 ||
			!notContacted.NextAnnounce.IsZero() || !notContacted.MinAnnounce.IsZero() || notContacted.NumPeers != -1 {
			t.Errorf("not contacted tracker: %+v", notContacted)
		}
		unreachable := trackers[4]
		if unreachable.Status != TorrentTrackerUnreachable || unreachable.Status.String() != "unreachable" || !unreachable.Updating ||
			unreachable.NextAnnounce != time.Unix(1795532400, 0) || unreachable.MinAnnounce != time.Unix(1795532300, 0) || len(unreachable.Endpoints) != 1 {
			t.Errorf("unreachable tracker: %+v", unreachable)
		}
		if ep := unreachable.Endpoints[0]; ep.Name != "172.17.0.2:6881" || ep.BitTorrentVersion != 1 || ep.Status != TorrentTrackerUnreachable ||
			ep.Message != "Connection refused" || ep.NextAnnounce != time.Unix(1795532400, 0) || ep.NumSeeds != -1 {
			t.Errorf("tracker endpoint: %+v", ep)
		}
		if TorrentTrackerError.String() != "tracker error" {
			t.Errorf("TorrentTrackerError.String(): %q", TorrentTrackerError.String())
		}
		// round trip
		data, err := json.Marshal(trackers)
		if err != nil {
			t.Fatalf("encoding trackers: %v", err)
		}
		var back []TorrentTracker
		if err = json.Unmarshal(data, &back); err != nil {
			t.Fatalf("decoding encoded trackers: %v", err)
		}
		if back[0].URL != TorrentTrackerDHT || back[4].NextAnnounce != unreachable.NextAnnounce || back[4].Endpoints[0].MinAnnounce != unreachable.Endpoints[0].MinAnnounce {
			t.Errorf("round trip mismatch: %+v", back)
		}
		if raw := encodedKeys(t, notContacted); raw["next_announce"] != float64(0) {
			t.Errorf("zero next_announce encoded as %v, want 0", raw["next_announce"])
		}
		// v5.0: no announce times, no endpoints
		if err = json.Unmarshal([]byte(offlineTrackers500Payload), &trackers); err != nil {
			t.Fatalf("decoding v5.0 trackers: %v", err)
		}
		if trackers[1].URL != "udp://tracker.opentrackr.org:1337" || trackers[1].Endpoints != nil || !trackers[1].NextAnnounce.IsZero() {
			t.Errorf("v5.0 tracker: %+v", trackers[1])
		}
	})

	t.Run("add_torrents_result", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			status  int
			body    string
			want    AddNewTorrentsResult
			wantErr bool
		}{
			{"5.3.1 partial failure", http.StatusOK, offlineAddPartial531Body, AddNewTorrentsResult{
				SuccessCount: 1, FailureCount: 1, AddedTorrentIDs: []string{"08ada5a7a6183aae1e09d831df6748d566095a10"},
			}, false},
			{"5.3.1 pending", http.StatusAccepted, `{"added_torrent_ids":[],"failure_count":0,"pending_count":1,"success_count":0}`, AddNewTorrentsResult{
				PendingCount: 1, AddedTorrentIDs: []string{},
			}, false},
			{"5.3.1 nothing added", http.StatusConflict, `Conflict`, AddNewTorrentsResult{}, true},
			{"5.0.0 partial failure", http.StatusOK, offlineAddPartial500Body, AddNewTorrentsResult{}, false},
			{"5.0.0 nothing added", http.StatusOK, offlineAddDup500Body, AddNewTorrentsResult{}, true},
		} {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/torrents/add") {
					w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			serverURL, _ := url.Parse(server.URL)
			c, err := New(serverURL, PasswordAuth("admin", "unused"))
			if err != nil {
				t.Fatalf("%s: creating client: %v", tc.name, err)
			}
			magnet, _ := url.Parse("magnet:?xt=urn:btih:dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c")
			result, err := c.AddNewTorrents(context.Background(), nil, []*url.URL{magnet}, nil)
			server.Close()
			if (err != nil) != tc.wantErr {
				t.Errorf("%s: unexpected error %v", tc.name, err)
			}
			if fmt.Sprintf("%+v", result) != fmt.Sprintf("%+v", tc.want) {
				t.Errorf("%s: got %+v, want %+v", tc.name, result, tc.want)
			}
			if tc.status == http.StatusConflict {
				var httpErr HTTPError
				if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusConflict || httpErr.Message != "Conflict" || httpErr.Error() != "409 Conflict" {
					t.Errorf("%s: expected a 409 HTTPError, got %#v", tc.name, err)
				}
			}
		}
	})

	t.Run("http_error", func(t *testing.T) {
		for _, tc := range []struct {
			err  HTTPError
			want string
		}{
			{HTTPError{StatusCode: http.StatusConflict, Message: "Incorrect torrent name"}, "409 Conflict: Incorrect torrent name"},
			{HTTPError{StatusCode: http.StatusBadRequest, Message: "Missing required parameters: url"}, "400 Bad Request: Missing required parameters: url"},
			{HTTPError{StatusCode: http.StatusForbidden}, "403 Forbidden"},
			{HTTPError{StatusCode: http.StatusForbidden, Message: "Forbidden"}, "403 Forbidden"},
		} {
			if got := tc.err.Error(); got != tc.want {
				t.Errorf("%#v.Error() = %q, want %q", tc.err, got, tc.want)
			}
			var httpErr HTTPError
			if wrapped := fmt.Errorf("executing request failed: %w", tc.err); !errors.As(wrapped, &httpErr) || httpErr != tc.err {
				t.Errorf("errors.As failed on %v", wrapped)
			}
		}
		// the message is read (trimmed, bounded) from the server response, including the 403 when auto-auth is off
		longMessage := strings.Repeat("x", 10*httpErrorMessageMaxSize)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/auth/logout"):
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, "Forbidden")
			case strings.HasSuffix(r.URL.Path, "/torrents/rename"):
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, "  Incorrect torrent name\n")
			default:
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, longMessage)
			}
		}))
		defer server.Close()
		serverURL, _ := url.Parse(server.URL)
		c, err := New(serverURL, PasswordAuth("admin", "unused"))
		if err != nil {
			t.Fatalf("creating client: %v", err)
		}
		var httpErr HTTPError
		err = c.RenameTorrent(context.Background(), "abc", "")
		if !errors.As(err, &httpErr) || httpErr != (HTTPError{StatusCode: http.StatusConflict, Message: "Incorrect torrent name"}) {
			t.Errorf("rename: got %#v (%v)", httpErr, err)
		}
		err = c.Logout(context.Background())
		if !errors.As(err, &httpErr) || httpErr != (HTTPError{StatusCode: http.StatusForbidden, Message: "Forbidden"}) || !strings.HasSuffix(err.Error(), "403 Forbidden") {
			t.Errorf("logout (no auto-auth): got %#v (%v)", httpErr, err)
		}
		err = c.DeleteTorrents(context.Background(), []string{"abc"}, false)
		if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusBadRequest || len(httpErr.Message) != httpErrorMessageMaxSize {
			t.Errorf("long message: got status %d and a %d bytes message (%v)", httpErr.StatusCode, len(httpErr.Message), err)
		}
	})

	t.Run("share_limits", func(t *testing.T) {
		// the zero value follows the global limits for every field
		params := ShareLimits{}.getLowLevelRepr()
		for key, want := range map[string]string{
			"ratioLimit": "-2", "seedingTimeLimit": "-2", "inactiveSeedingTimeLimit": "-2", "shareLimitAction": "Default", "shareLimitsMode": "Default",
		} {
			if params[key] != want {
				t.Errorf("ShareLimits{} %s: got %q, want %q", key, params[key], want)
			}
		}
		params = ShareLimits{RatioLimit: Float64(1.5), SeedingTimeLimit: Duration(90 * time.Minute), InactiveSeedingTimeLimit: Duration(NoSeedingTimeLimit)}.getLowLevelRepr()
		for key, want := range map[string]string{
			"ratioLimit": "1.5", "seedingTimeLimit": "90", "inactiveSeedingTimeLimit": "-1", "shareLimitAction": "Default", "shareLimitsMode": "Default",
		} {
			if params[key] != want {
				t.Errorf("custom limits %s: got %q, want %q", key, params[key], want)
			}
		}
		for _, invalid := range []ShareLimits{
			{RatioLimit: Float64(-3)},
			{SeedingTimeLimit: Duration(-3 * time.Minute)},
			{InactiveSeedingTimeLimit: Duration(-90 * time.Second)},
		} {
			if err := invalid.validate(); err == nil {
				t.Errorf("%+v: expected a validation error", invalid)
			}
		}
		if err := (ShareLimits{}).validate(); err != nil {
			t.Errorf("ShareLimits{}: %v", err)
		}
		// TorrentInfo.ShareLimits: the action and mode only when the server sends them
		limits := TorrentInfo{RatioLimit: 2, SeedingTimeLimit: GlobalSeedingTimeLimit, InactiveSeedingTimeLimit: NoSeedingTimeLimit, ShareLimitAction: ShareLimitActionStop}.ShareLimits()
		if *limits.RatioLimit != 2 || *limits.SeedingTimeLimit != GlobalSeedingTimeLimit || *limits.InactiveSeedingTimeLimit != NoSeedingTimeLimit ||
			*limits.Action != ShareLimitActionStop || limits.Mode != nil {
			t.Errorf("TorrentInfo.ShareLimits: %+v", limits)
		}
	})

	t.Run("categories_real_payloads", func(t *testing.T) {
		var cats531, cats500 map[string]Category
		if err := json.Unmarshal([]byte(offlineCategories531Payload), &cats531); err != nil {
			t.Fatalf("decoding v5.3.1 categories: %v", err)
		}
		if err := json.Unmarshal([]byte(offlineCategories500Payload), &cats500); err != nil {
			t.Fatalf("decoding v5.0.0 categories: %v", err)
		}
		for version, cats := range map[string]map[string]Category{"5.3.1": cats531, "5.0.0": cats500} {
			if a := cats["capA"]; a.SavePath != "/downloads/a" || !reflect.DeepEqual(a.DownloadPath, CategoryDownloadPath{Enabled: Bool(true), Path: "/downloads/a_inc"}) {
				t.Errorf("%s capA: %+v", version, a)
			}
			if b := cats["capB"]; !reflect.DeepEqual(b.DownloadPath, CategoryDownloadPath{Enabled: Bool(false)}) {
				t.Errorf("%s capB: %+v", version, b)
			}
			if c := cats["capC"]; c.DownloadPath != (CategoryDownloadPath{}) || c.RatioLimit != GlobalRatioLimit || c.SeedingTimeLimit != GlobalSeedingTimeLimit || c.InactiveSeedingTimeLimit != GlobalSeedingTimeLimit {
				t.Errorf("%s capC: %+v", version, c)
			}
		}
		if a := cats531["capA"]; a.RatioLimit != 1.5 || a.SeedingTimeLimit != 90*time.Minute || a.InactiveSeedingTimeLimit != NoSeedingTimeLimit ||
			a.ShareLimitAction != ShareLimitActionStop || a.ShareLimitsMode != ShareLimitsModeMatchAll {
			t.Errorf("5.3.1 capA share limits: %+v", a)
		}
		if a := cats500["capA"]; a.RatioLimit != GlobalRatioLimit || a.ShareLimitAction != "" {
			t.Errorf("5.0.0 capA share limits should follow the global ones: %+v", a)
		}
		// round trip as the server encodes it
		for name, cat := range cats531 {
			raw := encodedKeys(t, cat)
			var payload map[string]map[string]any
			if err := json.Unmarshal([]byte(offlineCategories531Payload), &payload); err != nil {
				t.Fatalf("decoding payload as maps: %v", err)
			}
			for key, want := range payload[name] {
				if fmt.Sprint(raw[key]) != fmt.Sprint(want) {
					t.Errorf("category %s key %s: encoded %v, server sent %v", name, key, raw[key], want)
				}
			}
		}
		// options translation
		params := CategoryOptions{SavePath: String("/a"), DownloadPath: &CategoryDownloadPath{Enabled: Bool(false)}, SeedingTimeLimit: Duration(2 * time.Hour), ShareLimitsMode: ShareLimitsModeMatchAny.Ptr()}.getLowLevelRepr()
		if len(params) != 4 || params["savePath"] != "/a" || params["downloadPathEnabled"] != "false" || params["seedingTimeLimit"] != "120" || params["shareLimitsMode"] != "MatchAny" {
			t.Errorf("category options: %v", params)
		}
		// the three download path states: global (an empty downloadPathEnabled), disabled, enabled with its path
		for _, test := range []struct {
			downloadPath *CategoryDownloadPath
			want         map[string]string
		}{
			{nil, map[string]string{}},
			{&CategoryDownloadPath{}, map[string]string{"downloadPathEnabled": ""}},
			{&CategoryDownloadPath{Enabled: Bool(false)}, map[string]string{"downloadPathEnabled": "false"}},
			{&CategoryDownloadPath{Enabled: Bool(true), Path: "/inc"}, map[string]string{"downloadPathEnabled": "true", "downloadPath": "/inc"}},
			{&CategoryDownloadPath{Enabled: Bool(true)}, map[string]string{"downloadPathEnabled": "true", "downloadPath": ""}},
		} {
			if params := (CategoryOptions{DownloadPath: test.downloadPath}).getLowLevelRepr(); !reflect.DeepEqual(params, test.want) {
				t.Errorf("download path %+v: got %v, want %v", test.downloadPath, params, test.want)
			}
		}
		for _, invalid := range []CategoryDownloadPath{{Path: "/a"}, {Enabled: Bool(false), Path: "/a"}} {
			if err := (CategoryOptions{DownloadPath: &invalid}).validate(); err == nil {
				t.Errorf("download path %+v: expected a validation error", invalid)
			}
		}
	})

	t.Run("contents_and_peers", func(t *testing.T) {
		var contents []TorrentContent
		if err := json.Unmarshal([]byte(`[{"availability":0,"index":0,"is_seed":false,"name":"Sintel/Sintel.mp4","piece_range":[0,986],"priority":7,"progress":0,"size":129241752},{"index":1,"name":"Sintel/poster.jpg","priority":0,"size":-1}]`), &contents); err != nil {
			t.Fatalf("decoding contents: %v", err)
		}
		if contents[0].Size.Bytes() != 129241752 || contents[0].Priority != FilePriorityMaximum || contents[1].Priority != FilePriorityIgnored || contents[1].Size != 0 {
			t.Errorf("contents: %+v", contents)
		}
		if raw := encodedKeys(t, contents[0]); raw["size"] != float64(129241752) || raw["priority"] != float64(7) {
			t.Errorf("encoded content: %v", raw)
		}
		if FilePriorityHigh.String() != "high" || FilePriority(3).String() != "Unknown (3)" {
			t.Errorf("FilePriority.String(): %q %q", FilePriorityHigh.String(), FilePriority(3).String())
		}
		var peers map[string]AddTorrentPeersResult
		if err := json.Unmarshal([]byte(`{"08ada5a7a6183aae1e09d831df6748d566095a10":{"added":1,"failed":1}}`), &peers); err != nil {
			t.Fatalf("decoding add peers result: %v", err)
		}
		if peers["08ada5a7a6183aae1e09d831df6748d566095a10"] != (AddTorrentPeersResult{Added: 1, Failed: 1}) {
			t.Errorf("add peers result: %+v", peers)
		}
	})

	t.Run("speeds_enums_and_piece_states", func(t *testing.T) {
		// Speed: SpeedFromBytes is the reverse of ToBytes, negative values are "no limit", 0 a zero Speed
		for _, bytes := range []int64{-1, 0, 1, 1024, 3 << 30} {
			if got := SpeedFromBytes(bytes).ToBytes(); got != bytes {
				t.Errorf("SpeedFromBytes(%d).ToBytes() = %d", bytes, got)
			}
		}
		if !SpeedFromBytes(-2).IsUnlimited() || SpeedFromBytes(0).IsUnlimited() || SpeedFromBytes(0) != (Speed{}) || UnlimitedSpeedLimit().String() != "unlimited" {
			t.Errorf("speed sentinels: %v %v %v", SpeedFromBytes(-2), SpeedFromBytes(0), UnlimitedSpeedLimit())
		}
		// setters: no limit (UnlimitedSpeedLimit or a zero Speed, or less than 1 byte/s) is -1, above int32 refused
		for limit, want := range map[Speed]string{
			UnlimitedSpeedLimit(): "-1", {}: "-1", {cunits.Speed{Bits: 4}}: "-1", SpeedFromBytes(1): "1", SpeedFromBytes(maxSpeedLimitBytes): "2147483647",
		} {
			if got, err := speedLimitParameter(limit); err != nil || got != want {
				t.Errorf("speedLimitParameter(%v) = %q, %v; want %q", limit, got, err, want)
			}
		}
		if _, err := speedLimitParameter(SpeedFromBytes(maxSpeedLimitBytes + 1)); err == nil {
			t.Error("speedLimitParameter above the server maximum: expected an error")
		}
		tooFast := SpeedFromBytes(1 << 31)
		if err := (AddNewTorrentsOptions{UploadLimit: &tooFast}).validate(); err == nil {
			t.Error("AddNewTorrentsOptions.UploadLimit above the server maximum: expected a validation error")
		}
		// piece states
		var states []PieceState
		if err := json.Unmarshal([]byte(`[0,0,2,1,0,0,2,1]`), &states); err != nil {
			t.Fatalf("decoding piece states: %v", err)
		}
		if want := []PieceState{PieceStateNotDownloaded, PieceStateNotDownloaded, PieceStateDownloaded, PieceStateDownloading,
			PieceStateNotDownloaded, PieceStateNotDownloaded, PieceStateDownloaded, PieceStateDownloading}; !slices.Equal(states, want) {
			t.Errorf("piece states: %v", states)
		}
		if encoded, _ := json.Marshal(states); string(encoded) != `[0,0,2,1,0,0,2,1]` {
			t.Errorf("piece states encoded as %s", encoded)
		}
		// every numeric enum renders known values by name and unknown ones the same way
		for value, want := range map[fmt.Stringer]string{
			PieceStateDownloading: "downloading", PieceState(3): "Unknown (3)",
			TorrentTrackerWorking: "working", TorrentTrackerStatus(9): "Unknown (9)",
			FilePriorityNormal: "normal", FilePriority(-1): "Unknown (-1)",
			LogMessageTypeWarning: "warning", LogMessageType(16): "Unknown (16)",
			TorrentFileAutoDeleteMode(7): "Unknown (7)", SchedulerDays(10): "Unknown (10)", EncryptionPreferred: "Prefer encryption",
			EncryptionMode(3): "Unknown (3)", DynDNSServiceNoIP: "Use NoIP", DynDNSService(-2): "Unknown (-2)",
			MaxRatioActionRemove: "Remove torrent", MaxRatioAction(4): "Unknown (4)", BitTorrentProtocolUTP: "μTP",
			BitTorrentProtocol(3): "Unknown (3)", UploadChokingAlgorithm(3): "Unknown (3)", UploadSlotsBehavior(2): "Unknown (2)",
			UTPTCPMixedMode(2): "Unknown (2)", DiskIOType(5): "Unknown (5)", DiskIOReadMode(2): "Unknown (2)", DiskIOWriteMode(3): "Unknown (3)",
		} {
			if got := value.String(); got != want {
				t.Errorf("%T(%v).String() = %q, want %q", value, value, got, want)
			}
		}
	})

	t.Run("add_options_form_fields", func(t *testing.T) {
		fields := AddNewTorrentsOptions{
			Stopped:          Bool(true),
			ContentLayout:    ContentLayoutNoSubfolder.Ptr(),
			SkipChecking:     Bool(true),
			ShareLimitAction: ShareLimitActionRemove.Ptr(),
			SeedingTimeLimit: Duration(NoSeedingTimeLimit),
			Forced:           Bool(false),
		}.getFormFields()
		got := make(map[string]string, len(fields))
		for _, field := range fields {
			got[field[0]] = field[1]
		}
		for key, want := range map[string]string{
			"stopped": "true", "contentLayout": "NoSubfolder", "skip_checking": "true", "seedMode": "true",
			"shareLimitAction": "Remove", "seedingTimeLimit": "-1", "forced": "false",
		} {
			if got[key] != want {
				t.Errorf("form field %s: got %q, want %q", key, got[key], want)
			}
		}
		if len(got) != 7 {
			t.Errorf("unexpected form fields: %v", got)
		}
		if err := (AddNewTorrentsOptions{RatioLimit: Float64(-5)}).validate(); err == nil {
			t.Error("ratio limit of -5: expected a validation error")
		}
	})

	t.Run("sync_maindata_real_payloads", func(t *testing.T) {
		var full MainDataDelta
		if err := json.Unmarshal([]byte(offlineSyncFullPayload), &full); err != nil {
			t.Fatalf("decoding full update: %v", err)
		}
		delta, found := full.Torrents["08ada5a7a6183aae1e09d831df6748d566095a10"]
		if !found || *delta.Name != "Sintel" || *delta.SeedingTimeLimit != GlobalSeedingTimeLimit || delta.MagnetURI == nil || !delta.DownloadSpeedLimit.IsUnlimited() {
			t.Errorf("unexpected full update torrent: %+v", delta)
		}
		var partial MainDataDelta
		if err := json.Unmarshal([]byte(offlineSyncPartialPayload), &partial); err != nil {
			t.Fatalf("decoding partial update: %v", err)
		}
		partialTorrent := partial.Torrents["08ada5a7a6183aae1e09d831df6748d566095a10"]
		if partial.RID != 2 || len(partial.Torrents) != 1 || partialTorrent.DownloadSpeedLimit.Bytes() != 1048576 {
			t.Errorf("unexpected partial update: %+v", partial)
		}
		// the absent keys stay nil: an absent dl_limit is not "unlimited", an absent name is not ""
		if partialTorrent.Name != nil || partialTorrent.UploadSpeedLimit != nil || partialTorrent.AddedOn != nil || partialTorrent.Tags != nil ||
			partial.ServerState.ConnectionStatus != nil || partial.ServerState.AllTimeDownloaded.Bytes() != 169376930 {
			t.Errorf("absent keys of the partial update are not nil: %+v / %+v", partialTorrent, *partial.ServerState)
		}
		// merged state: the partial update only overwrites dl_limit
		var state MainData
		state.Apply(full)
		state.Apply(partial)
		merged := state.Torrents["08ada5a7a6183aae1e09d831df6748d566095a10"]
		if merged.Hash != "08ada5a7a6183aae1e09d831df6748d566095a10" || merged.Name != "Sintel" || merged.DownloadSpeedLimit.Bytes() != 1048576 ||
			merged.State != TorrentStateStoppedDownloading ||
			state.ServerState.ConnectionStatus != ConnectionStatusConnected || state.ServerState.AllTimeDownloaded.Bytes() != 169376930 ||
			state.ServerState.RefreshInterval != 1500*time.Millisecond || state.RID != 2 {
			t.Errorf("unexpected merged state: %+v / %+v", merged, state.ServerState)
		}
		if hashes := state.Trackers["udp://tracker.opentrackr.org:1337"]; len(hashes) != 1 || hashes[0] != merged.Hash {
			t.Errorf("unexpected merged trackers: %v", state.Trackers)
		}
		// encoding a partial delta only writes its keys
		raw := encodedKeys(t, partial)
		torrents, _ := raw["torrents"].(map[string]any)
		if keys := torrents["08ada5a7a6183aae1e09d831df6748d566095a10"].(map[string]any); len(keys) != 1 || keys["dl_limit"] != float64(1048576) {
			t.Errorf("encoded partial torrent: %v", keys)
		}
	})

	t.Run("sync_maindata_sequences", func(t *testing.T) {
		const hash = "08ada5a7a6183aae1e09d831df6748d566095a10"
		for version, sequence := range map[string][]string{"5.2.4": offlineSyncSequence524, "5.0.0": offlineSyncSequence500} {
			var (
				state     MainData
				reference rawMainData
			)
			for step, payload := range sequence {
				label := fmt.Sprintf("%s step %d", version, step)
				var delta MainDataDelta
				if err := json.Unmarshal([]byte(payload), &delta); err != nil {
					t.Fatalf("%s: decoding delta: %v", label, err)
				}
				// paired encoding: the delta is written back with the keys (and values) the server sent
				var sent, encoded map[string]any
				if err := json.Unmarshal([]byte(payload), &sent); err != nil {
					t.Fatalf("%s: decoding payload as a map: %v", label, err)
				}
				encoded = encodedKeys(t, delta)
				compareWireMaps(t, label, encoded, sent)
				state.Apply(delta)
				reference.apply(t, []byte(payload))
				if !checkMainData(t, label, state, reference) {
					t.FailNow()
				}
			}
			if _, found := state.Torrents[hash]; found || len(state.Categories) != 0 || len(state.Trackers) != 0 || len(state.Tags) != 0 {
				t.Errorf("%s: removed items still in the final state: %+v", version, state)
			}
		}
		// intermediate states of the 5.2.4 sequence
		var state MainData
		for step, payload := range offlineSyncSequence524 {
			var delta MainDataDelta
			if err := json.Unmarshal([]byte(payload), &delta); err != nil {
				t.Fatalf("decoding delta: %v", err)
			}
			state.Apply(delta)
			torrent := state.Torrents[hash]
			switch step {
			case 1: // category created
				if cat := state.Categories["capcat"]; cat.Name != "capcat" || cat.SavePath != "/downloads/capcat" || cat.DownloadPath != (CategoryDownloadPath{}) || cat.RatioLimit != GlobalRatioLimit {
					t.Errorf("created category: %+v", cat)
				}
			case 2: // torrent added
				if torrent.Hash != hash || torrent.Name != "Sintel" || torrent.MagnetURI == nil || torrent.AddedOn.IsZero() || len(state.Trackers) == 0 {
					t.Errorf("added torrent: %+v", torrent)
				}
			case 5: // tag
				if !slices.Contains(torrent.Tags, "captag") || !slices.Contains(state.Tags, "captag") {
					t.Errorf("tag not merged: %v / %v", torrent.Tags, state.Tags)
				}
			case 6: // category set
				if torrent.Category != "capcat" {
					t.Errorf("category not merged: %q", torrent.Category)
				}
			case 7: // stopped
				if torrent.State != TorrentStateStoppedDownloading || torrent.Name != "Sintel" || torrent.DownloadSpeedLimit.Bytes() != 1048576 {
					t.Errorf("stopped torrent: state %s name %q limit %v", torrent.State, torrent.Name, torrent.DownloadSpeedLimit)
				}
			case 8: // category edited: only savePath sent, the share limits are kept
				if cat := state.Categories["capcat"]; cat.SavePath != "/downloads/capcat2" || cat.Name != "capcat" || cat.RatioLimit != GlobalRatioLimit || cat.ShareLimitAction != ShareLimitActionDefault {
					t.Errorf("edited category: %+v", cat)
				}
			case 10: // tag removed
				if len(torrent.Tags) != 0 || slices.Contains(state.Tags, "captag") {
					t.Errorf("tag not removed: %v / %v", torrent.Tags, state.Tags)
				}
			}
		}
		// a delta can be applied twice (idempotent) and a full update resets the state
		var full MainDataDelta
		if err := json.Unmarshal([]byte(offlineSyncSequence524[0]), &full); err != nil {
			t.Fatalf("decoding full update: %v", err)
		}
		state.Apply(full)
		if len(state.Torrents) != 0 || len(state.Categories) != 0 || state.RID != full.RID || state.Tags == nil {
			t.Errorf("full update did not reset the state: %+v", state)
		}
	})

	t.Run("sync_torrent_peers_sequence", func(t *testing.T) {
		var (
			state     = TorrentPeers{Hash: "08ada5a7a6183aae1e09d831df6748d566095a10"}
			reference rawTorrentPeers
		)
		for step, payload := range offlinePeersSequence524 {
			label := fmt.Sprintf("peers step %d", step)
			var delta TorrentPeersDelta
			if err := json.Unmarshal([]byte(payload), &delta); err != nil {
				t.Fatalf("%s: decoding delta: %v", label, err)
			}
			var sent map[string]any
			if err := json.Unmarshal([]byte(payload), &sent); err != nil {
				t.Fatalf("%s: decoding payload as a map: %v", label, err)
			}
			compareWireMaps(t, label, encodedKeys(t, delta), sent)
			state.Apply(delta)
			reference.apply(t, []byte(payload))
			checkTorrentPeers(t, label, state, reference)
		}
		if len(state.Peers) != 3 || !state.ShowFlags || state.RID != 2 {
			t.Fatalf("unexpected peers state: %+v", state)
		}
		if _, found := state.Peers["198.51.100.12:51413"]; found {
			t.Error("removed peer still in the state")
		}
		var peer TorrentPeer
		for address, candidate := range state.Peers {
			if strings.HasPrefix(address, "198.51.100.10:") {
				peer = candidate
			}
		}
		if peer.IP != "198.51.100.10" || peer.DownloadSpeed.Bytes() == 0 || peer.Downloaded.Bytes() == 0 || len(peer.Files) != 1 || peer.Files[0] != "Sintel/Sintel.mp4" ||
			peer.Connection == "" || peer.CountryCode == "" || peer.Flags == "" {
			t.Errorf("merged peer: %+v", peer)
		}
		// multiple files are newline-separated on the wire
		var multi TorrentPeer
		if err := json.Unmarshal([]byte(`{"files":"a/1.srt\na/2.srt","dl_speed":-1,"downloaded":2048,"country":null}`), &multi); err != nil {
			t.Fatalf("decoding peer: %v", err)
		}
		if !slices.Equal(multi.Files, []string{"a/1.srt", "a/2.srt"}) || multi.DownloadSpeed.Bytes() != 0 || multi.Downloaded.Bytes() != 2048 || multi.Country != "" {
			t.Errorf("decoded peer: %+v", multi)
		}
		if raw := encodedKeys(t, multi); raw["files"] != "a/1.srt\na/2.srt" || raw["downloaded"] != float64(2048) {
			t.Errorf("encoded peer: %v", raw)
		}
	})

	t.Run("sync_category_download_path", func(t *testing.T) {
		for _, tc := range []struct {
			payload string
			want    *CategoryDownloadPath
		}{
			{`{}`, nil},
			{`{"download_path":null}`, &CategoryDownloadPath{}},
			{`{"download_path":false}`, &CategoryDownloadPath{Enabled: Bool(false)}},
			{`{"download_path":"/inc"}`, &CategoryDownloadPath{Enabled: Bool(true), Path: "/inc"}},
		} {
			var delta CategoryDelta
			if err := json.Unmarshal([]byte(tc.payload), &delta); err != nil {
				t.Fatalf("decoding %s: %v", tc.payload, err)
			}
			if !reflect.DeepEqual(delta.DownloadPath, tc.want) {
				t.Errorf("%s: download path %+v, want %+v", tc.payload, delta.DownloadPath, tc.want)
			}
			if encoded := encodedKeys(t, delta); !reflect.DeepEqual(encoded, func() (m map[string]any) { _ = json.Unmarshal([]byte(tc.payload), &m); return }()) {
				t.Errorf("%s: encoded as %v", tc.payload, encoded)
			}
		}
		// a delta switching back to the global setting resets an enabled download path
		category := Category{Name: "c", DownloadPath: CategoryDownloadPath{Enabled: Bool(true), Path: "/inc"}}
		CategoryDelta{DownloadPath: &CategoryDownloadPath{}}.ApplyTo(&category)
		if category.DownloadPath != (CategoryDownloadPath{}) {
			t.Errorf("download path not reset: %+v", category)
		}
		var presence struct {
			Key optionalJSONValue `json:"key"`
		}
		if err := json.Unmarshal([]byte(`{"key":null}`), &presence); err != nil || !presence.Key.present || presence.Key.value != nil {
			t.Errorf("null key presence not detected: %+v (%v)", presence, err)
		}
	})

	t.Run("delta_fields_complete", func(t *testing.T) {
		for _, tc := range []struct {
			full, delta reflect.Type
			skip        []string // full fields with a different representation in the delta
			deltaFields int      // expected number of delta fields (-1: the delta is shared with a bigger type)
		}{
			{reflect.TypeOf(TorrentInfo{}), reflect.TypeOf(TorrentInfoDelta{}), nil, reflect.TypeOf(TorrentInfo{}).NumField()},
			{reflect.TypeOf(ServerState{}), reflect.TypeOf(ServerStateDelta{}), nil, reflect.TypeOf(ServerState{}).NumField()},
			{reflect.TypeOf(GlobalTransferInfo{}), reflect.TypeOf(ServerStateDelta{}), nil, -1},
			{reflect.TypeOf(TorrentPeer{}), reflect.TypeOf(TorrentPeerDelta{}), nil, reflect.TypeOf(TorrentPeer{}).NumField()},
			{reflect.TypeOf(Category{}), reflect.TypeOf(CategoryDelta{}), nil, reflect.TypeOf(Category{}).NumField()},
		} {
			for i := 0; i < tc.full.NumField(); i++ {
				field := tc.full.Field(i)
				if slices.Contains(tc.skip, field.Name) {
					continue
				}
				deltaField, found := tc.delta.FieldByName(field.Name)
				want := reflect.PointerTo(field.Type)
				if field.Type.Kind() == reflect.Pointer {
					want = field.Type // *url.URL: nil already means absent
				}
				if !found || deltaField.Type != want {
					t.Errorf("%s.%s (%v) has no %v counterpart in %s", tc.full.Name(), field.Name, field.Type, want, tc.delta.Name())
				}
			}
			if tc.deltaFields >= 0 && tc.delta.NumField() != tc.deltaFields {
				t.Errorf("%s has %d fields, want %d (for the %d fields of %s)", tc.delta.Name(), tc.delta.NumField(), tc.deltaFields, tc.full.NumField(), tc.full.Name())
			}
		}
		// ApplyTo copies every field: a full value goes through its delta unchanged
		var torrent TorrentInfo
		fillNonZero(t, reflect.ValueOf(&torrent).Elem())
		var copied TorrentInfo
		torrent.delta().ApplyTo(&copied)
		if !reflect.DeepEqual(copied, torrent) {
			t.Errorf("TorrentInfo through its delta:\n got %+v\nwant %+v", copied, torrent)
		}
		var serverState ServerState
		fillNonZero(t, reflect.ValueOf(&serverState).Elem())
		var copiedState ServerState
		serverState.delta().ApplyTo(&copiedState)
		if !reflect.DeepEqual(copiedState, serverState) {
			t.Errorf("ServerState through its delta:\n got %+v\nwant %+v", copiedState, serverState)
		}
		var peer TorrentPeer
		fillNonZero(t, reflect.ValueOf(&peer).Elem())
		var copiedPeer TorrentPeer
		peer.delta().ApplyTo(&copiedPeer)
		if !reflect.DeepEqual(copiedPeer, peer) {
			t.Errorf("TorrentPeer through its delta:\n got %+v\nwant %+v", copiedPeer, peer)
		}
		var category Category
		fillNonZero(t, reflect.ValueOf(&category).Elem())
		var copiedCategory Category
		category.delta().ApplyTo(&copiedCategory)
		if !reflect.DeepEqual(copiedCategory, category) {
			t.Errorf("Category through its delta:\n got %+v\nwant %+v", copiedCategory, category)
		}
		// and survives a JSON round trip (sentinels aside, every field has a wire representation)
		data, err := json.Marshal(torrent)
		if err != nil {
			t.Fatalf("encoding torrent: %v", err)
		}
		var back TorrentInfo
		if err = json.Unmarshal(data, &back); err != nil {
			t.Fatalf("decoding torrent: %v", err)
		}
		if diffs := diffTorrentInfos(back, torrent); len(diffs) != 0 || !reflect.DeepEqual(back, torrent) {
			t.Errorf("TorrentInfo JSON round trip: differing fields %v\n got %+v\nwant %+v", diffs, back, torrent)
		}
	})

	t.Run("server_state_and_transfer_info", func(t *testing.T) {
		const payload = `{"alltime_dl":8764,"alltime_ul":12040,"average_time_queue":46,"connection_status":"firewalled","dht_nodes":128,"dl_info_data":5928449,"dl_info_speed":269444,"dl_rate_limit":0,"free_space_on_disk":15407394816,"global_ratio":"1.37","last_external_address_v4":"203.0.113.7","last_external_address_v6":"","queued_io_jobs":2,"queued_tracker_announces":3,"queueing":true,"read_cache_hits":"12.50","read_cache_overload":"0","refresh_interval":1500,"request_latency":1234,"session_state":false,"total_buffers_size":2146304,"total_peer_connections":10,"total_queued_size":0,"total_wasted_session":112700,"up_info_data":0,"up_info_speed":0,"up_rate_limit":102400,"use_alt_speed_limits":false,"write_cache_overload":"0"}`
		var state ServerState
		if err := json.Unmarshal([]byte(payload), &state); err != nil {
			t.Fatalf("decoding server state: %v", err)
		}
		if state.ConnectionStatus != ConnectionStatusFirewalled || state.DownloadSpeed.Bytes() != 269444 || state.DownloadedSession.Bytes() != 5928449 ||
			!state.DownloadSpeedLimit.IsUnlimited() || state.UploadSpeedLimit.Bytes() != 102400 || state.FreeSpaceOnDisk.Bytes() != 15407394816 ||
			state.GlobalRatio != 1.37 || state.ReadCacheHits != 12.5 || state.RefreshInterval != 1500*time.Millisecond ||
			state.AverageTimeQueue != 46*time.Microsecond || state.RequestLatency != 1234*time.Microsecond || state.TotalBuffersSize.Bytes() != 2146304 ||
			state.QueuedTrackerAnnounces != 3 || state.LastExternalAddressV4 != "203.0.113.7" || state.AllTimeUploaded.Bytes() != 12040 {
			t.Errorf("unexpected server state: %+v", state)
		}
		var sent map[string]any
		_ = json.Unmarshal([]byte(payload), &sent)
		encodedState := encodedKeys(t, state)
		delete(encodedState, "use_subcategories") // the full type writes every key, this one is only sent by qBittorrent ≤ 5.1
		compareWireMaps(t, "server state", encodedState, sent)
		var unknownRatio ServerStateDelta
		if err := json.Unmarshal([]byte(`{"global_ratio":"-"}`), &unknownRatio); err != nil || *unknownRatio.GlobalRatio != -1 {
			t.Errorf("unknown global ratio: %v (%v)", unknownRatio.GlobalRatio, err)
		}
		if raw := encodedKeys(t, unknownRatio); raw["global_ratio"] != "-" || len(raw) != 1 {
			t.Errorf("encoded unknown global ratio: %v", raw)
		}
		// numbers formatted with the server system locale (Utils::String::fromDouble)
		for wire, want := range map[string]float64{
			"1.00": 1, "1,00": 1, "1.234,56": 1234.56, "1,234.56": 1234.56, "1\u202f234,56": 1234.56, "1\u00a0234,56": 1234.56,
			"12'345.67": 12345.67, "1.234.567,89": 1234567.89, "0": 0, "12,50": 12.5,
		} {
			var localized ServerStateDelta
			payload := fmt.Sprintf(`{"global_ratio":%q,"read_cache_hits":%q,"write_cache_overload":%q,"read_cache_overload":%q}`, wire, wire, wire, wire)
			if err := json.Unmarshal([]byte(payload), &localized); err != nil {
				t.Errorf("decoding localized %q: %v", wire, err)
				continue
			}
			for name, got := range map[string]*float64{"global_ratio": localized.GlobalRatio, "read_cache_hits": localized.ReadCacheHits,
				"write_cache_overload": localized.WriteCacheOverload, "read_cache_overload": localized.ReadCacheOverload} {
				if got == nil || *got != want {
					t.Errorf("localized %s %q: got %v, want %v", name, wire, got, want)
				}
			}
			if raw := encodedKeys(t, localized); raw["global_ratio"] != strconv.FormatFloat(want, 'f', 2, 64) && (want != 0 || raw["global_ratio"] != "0") {
				t.Errorf("encoded localized global ratio %q: %v", wire, raw["global_ratio"])
			}
		}
		// an unparsable value leaves the field unset without failing the decoding of the other keys
		for _, garbage := range []string{"garbage", "", "1,5", "١٫٠٠", "1.2.3,4567"} {
			var unparsable ServerStateDelta
			payload := fmt.Sprintf(`{"global_ratio":%q,"read_cache_hits":%q,"write_cache_overload":%q,"read_cache_overload":%q,"dht_nodes":7}`, garbage, garbage, garbage, garbage)
			if err := json.Unmarshal([]byte(payload), &unparsable); err != nil || unparsable.DHTNodes == nil || *unparsable.DHTNodes != 7 ||
				unparsable.GlobalRatio != nil || unparsable.ReadCacheHits != nil || unparsable.WriteCacheOverload != nil || unparsable.ReadCacheOverload != nil {
				t.Errorf("unparsable %q: %+v (%v)", garbage, unparsable, err)
			}
			var mainData MainDataDelta
			if err := json.Unmarshal([]byte(`{"rid":3,"server_state":`+payload+`}`), &mainData); err != nil || mainData.ServerState == nil || mainData.ServerState.GlobalRatio != nil {
				t.Errorf("main data with unparsable %q: %+v (%v)", garbage, mainData.ServerState, err)
			}
		}
		// a fresh server sends -1 until its first disk check
		var unknownFreeSpace ServerStateDelta
		if err := json.Unmarshal([]byte(`{"free_space_on_disk":-1}`), &unknownFreeSpace); err != nil || unknownFreeSpace.FreeSpaceOnDisk == nil || unknownFreeSpace.FreeSpaceOnDisk.Bytes() != 0 {
			t.Errorf("unknown free space: %v (%v)", unknownFreeSpace.FreeSpaceOnDisk, err)
		}
		// transfer info: the same conversions (captured from qBittorrent v5.1.2, address anonymized)
		const transferPayload = `{"connection_status":"firewalled","dht_nodes":83,"dl_info_data":0,"dl_info_speed":0,"dl_rate_limit":0,"last_external_address_v4":"203.0.113.7","last_external_address_v6":"","up_info_data":0,"up_info_speed":0,"up_rate_limit":0}`
		var info GlobalTransferInfo
		if err := json.Unmarshal([]byte(transferPayload), &info); err != nil {
			t.Fatalf("decoding transfer info: %v", err)
		}
		if info.ConnectionStatus != ConnectionStatusFirewalled || info.DHTNodes != 83 || !info.DownloadSpeedLimit.IsUnlimited() || !info.UploadSpeedLimit.IsUnlimited() || info.LastExternalAddressV4 != "203.0.113.7" {
			t.Errorf("unexpected transfer info: %+v", info)
		}
		var sentTransfer map[string]any
		_ = json.Unmarshal([]byte(transferPayload), &sentTransfer)
		compareWireMaps(t, "transfer info", encodedKeys(t, info), sentTransfer)
	})

	t.Run("preferences_payload", func(t *testing.T) {
		// keys of a qBittorrent v5.3.1 payload with values covering the enums and the int64 sizes
		const payload = `{"proxy_type":"SOCKS5","max_ratio_act":3,"dyndns_service":-1,"torrent_content_layout":"NoSubfolder","torrent_stop_condition":"MetadataReceived","share_limits_mode":"MatchAll","mail_notification_encryption_type":"STARTTLS","resume_data_storage_type":"SQLite","torrent_content_remove_option":"MoveToTrash","auto_delete_mode":2,"disk_io_type":4,"disk_io_read_mode":1,"disk_io_write_mode":2,"scheduler_days":9,"upload_slots_behavior":1,"upload_choking_algorithm":2,"utp_tcp_mixed_mode":1,"bittorrent_protocol":2,"encryption":1,"disk_queue_size":8589934592,"torrent_file_size_limit":104857600,"rss_fetch_delay":2,"max_ratio":1.5,"dl_limit":1048576,"scan_dirs":{"/watch/a":0,"/watch/b":"/downloads/b"},"banned_IPs":"192.0.2.1\n192.0.2.2","add_stopped_enabled":true}`
		var prefs ApplicationPreferences
		if err := json.Unmarshal([]byte(payload), &prefs); err != nil {
			t.Fatalf("decoding preferences: %v", err)
		}
		if *prefs.ProxyType != ProxyTypeSOCKS5 || *prefs.MaxRatioAct != MaxRatioActionRemoveWithContent || *prefs.DynDNSService != DynDNSServiceNone ||
			*prefs.TorrentContentLayout != ContentLayoutNoSubfolder || *prefs.TorrentStopCondition != StopConditionMetadataReceived ||
			*prefs.ShareLimitsMode != ShareLimitsModeMatchAll || *prefs.MailNotificationEncryptionType != SMTPEncryptionSTARTTLS ||
			*prefs.ResumeDataStorageType != ResumeDataStorageSQLite || *prefs.TorrentContentRemoveOption != TorrentContentRemoveMoveToTrash ||
			*prefs.AutoDeleteMode != TorrentFileAutoDeleteAlways || *prefs.DiskIOType != DiskIOTypePreadPwrite || *prefs.DiskIOWriteMode != DiskIOWriteModeWriteThrough ||
			*prefs.DiskQueueSize != 8589934592 || *prefs.RSSFetchDelay != 2 || *prefs.MaxRatio != 1.5 || *prefs.DlLimit != 1048576 ||
			prefs.ScanDirs == nil || (*prefs.ScanDirs)["/watch/b"] != "/downloads/b" || prefs.Locale != nil {
			t.Errorf("unexpected preferences: %#v", prefs)
		}
		var sent map[string]any
		_ = json.Unmarshal([]byte(payload), &sent)
		if encoded := encodedKeys(t, prefs); !reflect.DeepEqual(encoded, sent) {
			t.Errorf("preferences not encoded back as sent:\n got %v\nwant %v", encoded, sent)
		}
		for value, want := range map[fmt.Stringer]string{
			MaxRatioActionEnableSuperSeeding: "Enable super seeding for torrent", DynDNSServiceNone: "None", TorrentFileAutoDeleteIfAdded: "If added",
			DiskIOTypeMMap: "Memory mapped files", DiskIOReadModeEnableOSCache: "Enable OS cache", DiskIOWriteModeDisableOSCache: "Disable OS cache",
			LogMessageTypeCritical: "critical", LogMessageType(3): "Unknown (3)",
		} {
			if value.String() != want {
				t.Errorf("%T(%v).String() = %q, want %q", value, value, value.String(), want)
			}
		}
		// targeted update: only the set fields are sent
		if raw := encodedKeys(t, ApplicationPreferences{AddStoppedEnabled: Bool(false), ProxyType: ProxyTypeNone.Ptr(), RSSFetchDelay: Int64(5)}); len(raw) != 3 ||
			raw["add_stopped_enabled"] != false || raw["proxy_type"] != "None" || raw["rss_fetch_delay"] != float64(5) {
			t.Errorf("targeted preferences encoding: %v", raw)
		}
	})

	t.Run("rss_payloads", func(t *testing.T) {
		// derived from a qBittorrent v5.2.4 /api/v2/rss/items?withData=true capture (one article kept, its
		// description shortened), plus an empty folder, a feed without data and a folder holding an item named "uid"
		const payload = `{"probe":{"arch":{"articles":[{"creator":"Someone","date":"04 Jun 2026 12:27:57 +0000","description":"<p>news</p>","id":"tag:archlinux.org,2026-06-04:/news/x/","link":"https://archlinux.org/news/x/","title":"News title","torrentURL":"https://archlinux.org/news/x/"}],"hasError":false,"isLoading":false,"lastBuildDate":"Wed, 21 Oct 2026 19:29:36 +0000","refreshInterval":3600,"title":"Arch Linux: Recent news updates","uid":"{f76d5ee1-58f7-4b95-9fee-22beaa383070}","url":"https://archlinux.org/feeds/news/"},"empty":{},"tricky":{"uid":{"uid":"{00000000-0000-0000-0000-000000000001}","url":"https://example.org/rss"}}},"nodata":{"uid":"{00000000-0000-0000-0000-000000000002}","url":"https://example.org/feed"},"loading":{"articles":[],"hasError":true,"isLoading":false,"lastBuildDate":"","title":"","uid":"{00000000-0000-0000-0000-000000000003}","url":"https://example.org/broken"}}`
		var root RSSFolder
		if err := json.Unmarshal([]byte(payload), &root); err != nil {
			t.Fatalf("decoding RSS tree: %v", err)
		}
		feed := root["probe"].Folder["arch"].Feed
		if root["probe"].IsFeed() || feed == nil || !feed.HasData || feed.RefreshInterval != time.Hour || feed.Title == "" || len(feed.Articles) != 1 {
			t.Fatalf("unexpected RSS tree: %+v", root)
		}
		article := feed.Articles[0]
		if article.ID == "" || !article.Date.Equal(time.Date(2026, time.June, 4, 12, 27, 57, 0, time.UTC)) || article.IsRead ||
			article.Extra["creator"] != "Someone" || len(article.Extra) != 1 || article.Author != "" {
			t.Errorf("unexpected article: %+v", article)
		}
		if empty := root["probe"].Folder["empty"]; empty.IsFeed() || empty.Folder == nil || len(empty.Folder) != 0 {
			t.Errorf("empty folder: %+v", empty)
		}
		if tricky := root["probe"].Folder["tricky"]; tricky.IsFeed() || tricky.Folder["uid"].Feed == nil || tricky.Folder["uid"].Feed.URL != "https://example.org/rss" {
			t.Errorf("folder holding an item named uid: %+v", tricky)
		}
		if nodata := root["nodata"].Feed; nodata == nil || nodata.HasData || nodata.Articles != nil || nodata.RefreshInterval != 0 {
			t.Errorf("feed without data: %+v", root["nodata"])
		}
		if broken := root["loading"].Feed; broken == nil || !broken.HasData || !broken.HasError || broken.Articles == nil || len(broken.Articles) != 0 {
			t.Errorf("feed with data and no article: %+v", root["loading"])
		}
		var sent map[string]any
		_ = json.Unmarshal([]byte(payload), &sent)
		if encoded := encodedKeys(t, root); !reflect.DeepEqual(encoded, sent) {
			t.Errorf("RSS tree not encoded back as sent:\n got %v\nwant %v", encoded, sent)
		}
		// rules captured from qBittorrent v5.3.1 and v5.0.0 (lastMatch set through setRule)
		for version, rulePayload := range map[string]string{
			"5.3.1": `{"addPaused":null,"affectedFeeds":["https://archlinux.org/feeds/news/"],"assignedCategory":"","enabled":false,"episodeFilter":"","ignoreDays":0,"lastMatch":"04 Mar 2026 05:06:07 +0100","mustContain":"Arch","mustNotContain":"","previouslyMatchedEpisodes":[],"priority":0,"savePath":"","smartFilter":false,"torrentContentLayout":null,"torrentParams":{"category":"","download_limit":-1,"download_path":"","inactive_seeding_time_limit":-2,"operating_mode":"AutoManaged","ratio_limit":-2,"save_path":"","seed_mode":false,"seeding_time_limit":-2,"share_limit_action":"Default","share_limits_mode":"Default","ssl_certificate":"","ssl_dh_params":"","ssl_private_key":"","tags":[],"upload_limit":-1},"useRegex":false}`,
			"5.0.0": `{"addPaused":true,"affectedFeeds":["https://archlinux.org/feeds/news/"],"assignedCategory":"","enabled":true,"episodeFilter":"","ignoreDays":0,"lastMatch":"","mustContain":"Arch","mustNotContain":"","previouslyMatchedEpisodes":[],"priority":0,"savePath":"/downloads/rss","smartFilter":false,"torrentContentLayout":"Subfolder","torrentParams":{"category":"","download_limit":-1,"download_path":"","inactive_seeding_time_limit":-2,"operating_mode":"AutoManaged","ratio_limit":-2,"save_path":"/downloads/rss","seeding_time_limit":90,"share_limit_action":"Default","skip_checking":false,"ssl_certificate":"","ssl_dh_params":"","ssl_private_key":"","stopped":true,"tags":["a"],"upload_limit":1048576,"use_auto_tmm":false,"content_layout":"Subfolder"},"useRegex":false}`,
		} {
			var rule RSSAutoDownloadingRule
			if err := json.Unmarshal([]byte(rulePayload), &rule); err != nil {
				t.Fatalf("%s: decoding rule: %v", version, err)
			}
			if rule.TorrentParams == nil || rule.TorrentParams.DownloadLimit == nil || !rule.TorrentParams.DownloadLimit.IsUnlimited() ||
				*rule.TorrentParams.InactiveSeedingTimeLimit != GlobalSeedingTimeLimit || rule.TorrentParams.Tags == nil {
				t.Errorf("%s: unexpected rule: %+v / %+v", version, rule, rule.TorrentParams)
			}
			switch version {
			case "5.3.1":
				if !rule.LastMatch.Equal(time.Date(2026, time.March, 4, 4, 6, 7, 0, time.UTC)) || rule.AddPaused != nil || rule.TorrentContentLayout != nil || rule.TorrentParams.SeedMode == nil {
					t.Errorf("%s: unexpected rule: %+v", version, rule)
				}
			case "5.0.0":
				if !rule.LastMatch.IsZero() || !*rule.AddPaused || *rule.TorrentContentLayout != ContentLayoutSubfolder || *rule.TorrentParams.SeedingTimeLimit != 90*time.Minute ||
					rule.TorrentParams.UploadLimit.Bytes() != 1048576 || *rule.TorrentParams.ContentLayout != ContentLayoutSubfolder || rule.TorrentParams.SkipChecking == nil {
					t.Errorf("%s: unexpected rule: %+v / %+v", version, rule, rule.TorrentParams)
				}
			}
			var sentRule map[string]any
			_ = json.Unmarshal([]byte(rulePayload), &sentRule)
			if encoded := encodedKeys(t, rule); !reflect.DeepEqual(encoded, sentRule) {
				t.Errorf("%s: rule not encoded back as sent:\n got %v\nwant %v", version, encoded, sentRule)
			}
		}
		// a rule built from scratch sends the legacy fields and no torrent params
		if raw := encodedKeys(t, RSSAutoDownloadingRule{Enabled: true, MustContain: "x"}); raw["torrentParams"] != nil || raw["lastMatch"] != "" || raw["addPaused"] != nil {
			t.Errorf("encoded new rule: %v", raw)
		}
	})

	t.Run("search_and_log_payloads", func(t *testing.T) {
		// result keys as built by searchcontroller.cpp (values from a local test plugin)
		const results = `{"results":[{"descrLink":"http://example.invalid/0","engineName":"p2dummy","fileName":"Result 0 sintel","fileSize":1048576,"fileUrl":"magnet:?xt=urn:btih:0000000000000000000000000000000000000000","nbLeechers":1,"nbSeeders":5,"pubDate":1700000000,"siteUrl":"http://example.invalid"},{"descrLink":"","engineName":"p2dummy","fileName":"unknown","fileSize":-1,"fileUrl":"magnet:?xt=urn:btih:1111111111111111111111111111111111111111","nbLeechers":-1,"nbSeeders":-1,"pubDate":-1,"siteUrl":"http://example.invalid"}],"status":"Stopped","total":2}`
		var decoded SearchResults
		if err := json.Unmarshal([]byte(results), &decoded); err != nil {
			t.Fatalf("decoding search results: %v", err)
		}
		first, second := decoded.Results[0], decoded.Results[1]
		if decoded.Status != SearchJobStatusStopped || first.FileSize.Bytes() != 1048576 || !first.PubDate.Equal(time.Unix(1700000000, 0)) || first.EngineName != "p2dummy" ||
			second.FileSize != 0 || !second.PubDate.IsZero() || second.NumSeeders != -1 {
			t.Errorf("unexpected search results: %+v", decoded)
		}
		raw := encodedKeys(t, decoded)
		if back := raw["results"].([]any)[1].(map[string]any); back["pubDate"] != float64(-1) || back["fileSize"] != float64(0) {
			t.Errorf("encoded unknown result: %v", back)
		}
		var jobs []SearchJob
		if err := json.Unmarshal([]byte(`[{"category":"all","id":3,"pattern":"sintel","plugins":["p2dummy"],"status":"Running","total":0}]`), &jobs); err != nil {
			t.Fatalf("decoding search status: %v", err)
		}
		if jobs[0].Status != SearchJobStatusRunning || jobs[0].Pattern != "sintel" || !slices.Equal(jobs[0].Plugins, []string{"p2dummy"}) || jobs[0].Category != SearchCategoryAll {
			t.Errorf("unexpected search status: %+v", jobs)
		}
		var entries []LogEntry
		if err := json.Unmarshal([]byte(`[{"id":0,"message":"qBittorrent v5.3.1 started","timestamp":1795532260,"type":1},{"id":1,"message":"x","timestamp":1795532261,"type":8}]`), &entries); err != nil {
			t.Fatalf("decoding log: %v", err)
		}
		if entries[1].Type != LogMessageTypeCritical || !entries[0].Timestamp.Equal(time.Unix(1795532260, 0)) {
			t.Errorf("unexpected log entries: %+v", entries)
		}
		var peers []PeerLogEntry
		if err := json.Unmarshal([]byte(`[{"blocked":true,"id":0,"ip":"192.0.2.77","reason":"IP filter","timestamp":1795532262}]`), &peers); err != nil {
			t.Fatalf("decoding peer log: %v", err)
		}
		if !peers[0].Blocked || peers[0].Reason != "IP filter" || peers[0].Timestamp.Unix() != 1795532262 {
			t.Errorf("unexpected peer log entries: %+v", peers)
		}
		if raw := encodedKeys(t, peers[0]); raw["timestamp"] != float64(1795532262) || raw["ip"] != "192.0.2.77" {
			t.Errorf("encoded peer log entry: %v", raw)
		}
	})

	t.Run("marshal_value_receivers", func(t *testing.T) {
		u, _ := url.Parse("udp://tracker.example.org:1337/announce")
		// values (not pointers) must use the custom encoding
		ti := TorrentInfo{AddedOn: time.Unix(1700000000, 0), MagnetURI: u, SeedingTimeLimit: time.Hour}
		tgp := TorrentGenericProperties{AdditionDate: time.Unix(1700000000, 0), TimeElapsed: time.Minute}
		tt := TorrentTracker{URL: u.String(), Status: TorrentTrackerWorking, NextAnnounce: time.Unix(1700000000, 0)}
		tw := TorrentWebSeed{URL: u}
		content := TorrentContent{Size: SpeedFromBytes(2048).Bits, PieceRange: []int{0, 1}}
		cat := Category{Name: "c", DownloadPath: CategoryDownloadPath{Enabled: Bool(true), Path: "/inc"}, SeedingTimeLimit: time.Hour}
		for name, tc := range map[string]struct {
			value any
			want  string
		}{
			"TorrentInfo":              {ti, `"seeding_time_limit":60`},
			"TorrentInfo magnet":       {ti, `"magnet_uri":"udp://tracker.example.org:1337/announce"`},
			"TorrentInfo added_on":     {ti, `"added_on":1700000000`},
			"TorrentGenericProperties": {tgp, `"time_elapsed":60`},
			"TorrentTracker":           {tt, `"next_announce":1700000000`},
			"TorrentWebSeed":           {tw, `"url":"udp://tracker.example.org:1337/announce"`},
			"TorrentContent":           {content, `"size":2048`},
			"Category":                 {cat, `"download_path":"/inc"`},
			"Category seeding":         {cat, `"seeding_time_limit":60`},
		} {
			data, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatalf("%s: encoding value: %v", name, err)
			}
			if !strings.Contains(string(data), tc.want) {
				t.Errorf("%s: encoded value %s does not contain %s", name, data, tc.want)
			}
		}
		// zero values (nil URLs) must not panic and must encode URLs as empty strings
		for name, value := range map[string]any{
			"TorrentInfo":              TorrentInfo{},
			"TorrentGenericProperties": TorrentGenericProperties{},
			"TorrentTracker":           TorrentTracker{},
			"TorrentWebSeed":           TorrentWebSeed{},
			"*TorrentTracker":          &TorrentTracker{},
		} {
			data, err := json.Marshal(value)
			if err != nil {
				t.Fatalf("%s: encoding zero value: %v", name, err)
			}
			if strings.Contains(string(data), "null") {
				t.Errorf("%s: zero value encoded with null: %s", name, data)
			}
		}
	})
	t.Run("url_double_decoding", func(t *testing.T) {
		// what the server gets: the form value split on "|", then QUrl::fromPercentEncoding(url.toLatin1())
		samples := []string{
			"http://t.example.com/announce?pk=a%2Bb", "http://t.example.com/my%20file", "http://t.example.com/x%2Fy",
			"http://t.example.com/a+b", "http://t.example.com/café€", "http://t.example.com/a?x=1|2",
			"http://t.example.com/a?x=%25zz", "udp://tracker.example.org:1337/announce",
		}
		for _, sample := range samples {
			escaped := escapeURLForDoubleDecoding(sample)
			if parts := strings.Split(escaped, "|"); len(parts) != 1 || serverSecondDecoding(parts[0]) != sample {
				t.Errorf("escapeURLForDoubleDecoding(%q) = %q: the server would get %q", sample, escaped, serverSecondDecoding(escaped))
			}
			// the IRI escaping only touches the characters a URI cannot contain, "%" stays
			iri := escapeURLInvalidCharacters(sample)
			if strings.ContainsAny(iri, " |é") || strings.Count(iri, "%") < strings.Count(sample, "%") {
				t.Errorf("escapeURLInvalidCharacters(%q) = %q", sample, iri)
			}
		}
		if got := escapeURLInvalidCharacters("http://h/café x|y%2B"); got != "http://h/caf%C3%A9%20x%7Cy%2B" {
			t.Errorf("escapeURLInvalidCharacters: %q", got)
		}

		// the requests: what each method sends for the URLs
		var (
			lock     sync.Mutex
			requests []url.Values
			paths    []string
			methods  []string
			trackers = `[]`
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseForm(); err != nil {
				t.Errorf("parsing form: %v", err)
			}
			lock.Lock()
			requests = append(requests, r.Form)
			paths = append(paths, strings.TrimPrefix(r.URL.Path, "/api/v2/"))
			methods = append(methods, r.Method)
			body := trackers
			lock.Unlock()
			switch {
			case strings.HasSuffix(r.URL.Path, "/torrents/trackers"):
				w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
				_, _ = io.WriteString(w, body)
			case strings.HasSuffix(r.URL.Path, "/torrentcreator/addTask"):
				w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
				_, _ = io.WriteString(w, `{"taskID":"t1"}`)
			case strings.HasSuffix(r.URL.Path, "/torrents/fetchMetadata"):
				w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
				_, _ = io.WriteString(w, `{}`)
			case strings.HasSuffix(r.URL.Path, "/torrents/saveMetadata"):
				w.Header().Set(contentTypeHeader, "application/x-bittorrent")
				_, _ = io.WriteString(w, "d4:infodee")
			default:
				w.WriteHeader(http.StatusNoContent)
			}
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		reset := func(trackerList string) {
			lock.Lock()
			defer lock.Unlock()
			requests, paths, methods, trackers = nil, nil, nil, trackerList
		}
		hash := "0123456789abcdef0123456789abcdef01234567"
		special, plain, piped := "http://t.example.com/a%2Bb/café", "http://t.example.com/plain", "http://t.example.com/a?x=1|2"

		// removeTrackers: escaped; for a single torrent, the URLs still there are sent again as is (qBittorrent < 5.0.4)
		reset(fmt.Sprintf(`[{"url":%q,"tier":0},{"url":%q,"tier":0}]`, special, piped))
		if err = c.RemoveTorrentTrackers(ctx, []string{hash}, []string{special, plain, piped}); err != nil {
			t.Fatalf("RemoveTorrentTrackers: %v", err)
		}
		wantEscaped := escapeURLForDoubleDecoding(special) + "|" + plain + "|" + escapeURLForDoubleDecoding(piped)
		if len(requests) != 3 || paths[1] != "torrents/trackers" || requests[0].Get("urls") != wantEscaped || requests[2].Get("urls") != special {
			t.Errorf("RemoveTorrentTrackers (server not decoding): %v %v", paths, requests)
		}
		reset(`[]`) // a server decoding them removed them all at once
		if err = c.RemoveTorrentTrackers(ctx, []string{hash}, []string{special, plain}); err != nil || len(requests) != 2 {
			t.Errorf("RemoveTorrentTrackers (server decoding): err %v, requests %v %v", err, paths, requests)
		}
		reset(`[]`) // several torrents need qBittorrent ≥ 5.2, which decodes them: a single request
		if err = c.RemoveTorrentTrackers(ctx, []string{AllTorrents}, []string{special}); err != nil || len(requests) != 1 {
			t.Errorf("RemoveTorrentTrackers (all torrents): err %v, requests %v %v", err, paths, requests)
		}
		// reannounce and web seeds: escaped
		reset(`[]`)
		if err = c.ReannounceTorrents(ctx, []string{hash}, []string{special, piped}); err != nil ||
			requests[0].Get("urls") != escapeURLForDoubleDecoding(special)+"|"+escapeURLForDoubleDecoding(piped) {
			t.Errorf("ReannounceTorrents: err %v, requests %v", err, requests)
		}
		seed, _ := url.Parse("http://ws.example.com/my%20file/a%2Bb?q=café")
		reset(`[]`)
		if err = c.AddTorrentWebSeeds(ctx, hash, []*url.URL{seed, seed}); err != nil ||
			serverSecondDecoding(requests[0].Get("urls")) != seed.String()+"|"+seed.String() {
			t.Errorf("AddTorrentWebSeeds: err %v, requests %v", err, requests)
		}
		reset(`[]`)
		if err = c.EditTorrentWebSeed(ctx, hash, seed, seed); err != nil || serverSecondDecoding(requests[0].Get("origUrl")) != seed.String() ||
			serverSecondDecoding(requests[0].Get("newUrl")) != seed.String() {
			t.Errorf("EditTorrentWebSeed: err %v, requests %v", err, requests)
		}
		if pipeSeed, _ := url.Parse("http://ws.example.com/p?a=1|2"); c.AddTorrentWebSeeds(ctx, hash, []*url.URL{pipeSeed}) == nil {
			t.Error("AddTorrentWebSeeds with a raw |: expected an error")
		}
		// torrent creator and metadata source: the URI invalid characters only ("|" included)
		reset(`[]`)
		if _, err = c.AddTorrentCreatorTask(ctx, TorrentCreatorTaskOptions{SourcePath: "/src", Trackers: [][]string{{special}, {piped}},
			URLSeeds: []string{"http://ws.example.com/café x"}}); err != nil {
			t.Fatalf("AddTorrentCreatorTask: %v", err)
		}
		if requests[0].Get("trackers") != "http://t.example.com/a%2Bb/caf%C3%A9||http://t.example.com/a?x=1%7C2" ||
			requests[0].Get("urlSeeds") != "http://ws.example.com/caf%C3%A9%20x" {
			t.Errorf("AddTorrentCreatorTask: %v", requests[0])
		}
		reset(`[]`)
		magnet := " magnet:?xt=urn:btih:" + hash + "&dn=café %2B&tr=udp%3A%2F%2Ft "
		if _, err = c.FetchTorrentMetadata(ctx, magnet, ""); err != nil {
			t.Fatalf("FetchTorrentMetadata: %v", err)
		}
		if _, err = c.SaveTorrentMetadata(ctx, magnet); err != nil {
			t.Fatalf("SaveTorrentMetadata: %v", err)
		}
		wantSource := "magnet:?xt=urn:btih:" + hash + "&dn=caf%C3%A9%20%2B&tr=udp%3A%2F%2Ft"
		if requests[0].Get("source") != wantSource || requests[1].Get("source") != wantSource || methods[1] != http.MethodPost {
			t.Errorf("metadata source: %v %v", methods, requests)
		}

		// the reads taking free text are POST requests: qBittorrent ≤ 5.3.0 turns the "+" of a query string into spaces
		reset(`[]`)
		_, _ = c.GetTorrentList(ctx, &TorrentListFilters{Category: String("c+d"), Tag: String("t+u")})
		_, _ = c.GetFreeSpaceAtPath(ctx, "/a+b")
		_, _ = c.GetDirectoryContent(ctx, "/a+b", "")
		_, _ = c.GetDirectoryContentWithMetadata(ctx, "/a+b", "")
		_, _ = c.GetNetworkInterfaceAddresses(ctx, "a+b")
		_, _ = c.LoadClientData(ctx, []string{"a+b"})
		_, _ = c.GetRSSArticlesMatchingRule(ctx, "a+b")
		if content, err := c.DownloadTorrentFileByPath(ctx, hash, "dir/a+b.txt"); err == nil {
			_ = content.Close()
		}
		for index, method := range methods {
			if method != http.MethodPost || !strings.Contains(fmt.Sprint(requests[index]), "+") {
				t.Errorf("%s: sent with %s, form %v", paths[index], method, requests[index])
			}
		}
		if len(methods) != 8 {
			t.Errorf("free text reads: %d requests, want 8 (%v)", len(methods), paths)
		}
		// an empty, non nil, hash filter matches no torrent: no request (the server would list every torrent)
		reset(`[]`)
		if list, err := c.GetTorrentList(ctx, &TorrentListFilters{Hashes: []string{}}); err != nil || list == nil || len(list) != 0 || len(requests) != 0 {
			t.Errorf("GetTorrentList with an empty hash filter: %v, %v, %d requests", list, err, len(requests))
		}
	})

	t.Run("login_without_origin", func(t *testing.T) {
		// the login carries neither Origin nor Referer (accepted by the CSRF protection of every v5 server, which
		// compares an Origin with the Host header it receives): an IPv6 endpoint logs in
		listener, err := net.Listen("tcp", "[::1]:0")
		if err != nil {
			t.Skipf("no IPv6 loopback on this host: %v", err)
		}
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/auth/login") {
				if r.Header.Get("Origin") != "" || r.Header.Get("Referer") != "" {
					t.Errorf("login sent with Origin %q, Referer %q", r.Header.Get("Origin"), r.Header.Get("Referer"))
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				http.SetCookie(w, &http.Cookie{Name: "SID", Value: "s", Path: "/"})
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "Ok.")
				return
			}
			if cookie, err := r.Cookie("SID"); err != nil || cookie.Value != "s" {
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, "Forbidden")
				return
			}
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			_, _ = io.WriteString(w, "v5.3.1")
		}))
		server.Listener = listener
		server.Start()
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, PasswordAuth("admin", "secret"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if version, err := c.GetApplicationVersion(context.Background()); err != nil || version != "v5.3.1" {
			t.Errorf("IPv6 endpoint %s: %q, %v", server.URL, version, err)
		}
	})

	t.Run("read_torrents_files_duplicates", func(t *testing.T) {
		dir := t.TempDir()
		for _, name := range []string{"a/x.torrent", "b/x.torrent", "b/y.torrent"} {
			path := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(name), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if content, err := ReadTorrentFiles([]string{filepath.Join(dir, "a/x.torrent"), filepath.Join(dir, "b/y.torrent")}); err != nil ||
			len(content) != 2 || string(content["x.torrent"]) != "a/x.torrent" {
			t.Errorf("ReadTorrentFiles: %v, %v", content, err)
		}
		if content, err := ReadTorrentFiles([]string{filepath.Join(dir, "a/x.torrent"), filepath.Join(dir, "b/x.torrent")}); err == nil || content != nil {
			t.Errorf("ReadTorrentFiles with two x.torrent: expected an error, got %v", content)
		}
	})

	t.Run("peers_country_null", func(t *testing.T) {
		// qBittorrent ≥ 5.3 sends null countries once country resolution is turned off: they must be cleared
		state := TorrentPeers{Hash: "h"}
		for step, tc := range []struct {
			payload      string
			country, cc  string
			showFlags    bool
			wantedClient string
		}{
			{`{"full_update":true,"rid":1,"show_flags":true,"peers":{"p:1":{"client":"c","country":"France","country_code":"fr"}}}`, "France", "fr", true, "c"},
			{`{"rid":2,"peers":{"p:1":{"client":"d"}}}`, "France", "fr", true, "d"},
			{`{"rid":3,"show_flags":false,"peers":{"p:1":{"country":null,"country_code":null}}}`, "", "", false, "d"},
			{`{"rid":4,"peers":{"p:1":{"client":"e"}}}`, "", "", false, "e"},
		} {
			var delta TorrentPeersDelta
			if err := json.Unmarshal([]byte(tc.payload), &delta); err != nil {
				t.Fatalf("step %d: %v", step, err)
			}
			state.Apply(delta)
			peer := state.Peers["p:1"]
			if peer.Country != tc.country || peer.CountryCode != tc.cc || state.ShowFlags != tc.showFlags || peer.Client != tc.wantedClient {
				t.Errorf("step %d: state %+v, peer %+v", step, state, peer)
			}
		}
		// qBittorrent ≤ 5.1 stops sending the country keys instead: show_flags false clears them too
		old := TorrentPeers{Hash: "h"}
		for _, payload := range []string{`{"full_update":true,"rid":1,"show_flags":true,"peers":{"p:1":{"client":"c","country":"France","country_code":"fr"}}}`,
			`{"rid":2,"show_flags":false}`} {
			var oldDelta TorrentPeersDelta
			if err := json.Unmarshal([]byte(payload), &oldDelta); err != nil {
				t.Fatalf("decoding %s: %v", payload, err)
			}
			old.Apply(oldDelta)
		}
		if peer := old.Peers["p:1"]; peer.Country != "" || peer.CountryCode != "" || peer.Client != "c" || old.ShowFlags {
			t.Errorf("show_flags false (keys absent): %+v", old)
		}
		var delta TorrentPeerDelta
		if err := json.Unmarshal([]byte(`{"country":null}`), &delta); err != nil || delta.Country == nil || *delta.Country != "" || delta.CountryCode != nil {
			t.Errorf("null country: %+v, %v", delta, err)
		}
		if err := json.Unmarshal([]byte(`{"country":1}`), &delta); err == nil {
			t.Error("numeric country: expected an error")
		}
	})

	t.Run("preferences_redaction", func(t *testing.T) {
		secrets := []string{"webui-pa55", "qbt_apikey123", "proxy-pa55", "mail-pa55", "dyndns-pa55"}
		prefs := ApplicationPreferences{
			WebUIPassword: String(secrets[0]), WebUIAPIKey: String(secrets[1]), ProxyPassword: String(secrets[2]),
			MailNotificationPassword: String(secrets[3]), DynDNSPassword: String(secrets[4]),
			ProxyUsername: String("proxy-user"), SavePath: String("/downloads"),
		}
		for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
			for _, value := range []any{prefs, &prefs} {
				printed := fmt.Sprintf(format, value)
				for _, secret := range secrets {
					if strings.Contains(printed, secret) {
						t.Errorf("%s of %T reveals %q: %s", format, value, secret, printed)
					}
				}
				if strings.Count(printed, preferencesRedactedValue) != len(secrets) || !strings.Contains(printed, "proxy-user") || !strings.Contains(printed, "/downloads") {
					t.Errorf("%s of %T: %s", format, value, printed)
				}
			}
		}
		// an empty credential is printed as is, the encoding itself is untouched
		if printed := (ApplicationPreferences{WebUIAPIKey: String("")}).String(); strings.Contains(printed, preferencesRedactedValue) {
			t.Errorf("empty API key: %s", printed)
		}
		if raw := encodedKeys(t, prefs); raw["proxy_password"] != secrets[2] {
			t.Errorf("encoding: %v", raw)
		}
	})

	t.Run("new_nil_http_client", func(t *testing.T) {
		endpoint, _ := url.Parse("http://127.0.0.1:8080")
		if c, err := New(endpoint, NoAuth(), WithHTTPClient(nil)); err == nil || c != nil {
			t.Errorf("New with a nil HTTP client: %v, %v", c, err)
		}
	})

	t.Run("wire_round_trip", func(t *testing.T) {
		// Go -> wire -> Go is the identity for the zero value and a filled value of every wire type
		for _, zero := range wireTypes {
			decoded, encoded := wireRoundTrip(t, zero)
			if _, isItem := zero.(RSSItem); isItem {
				zero = RSSItem{Folder: RSSFolder{}} // the zero RSSItem is an empty folder
			}
			for _, difference := range wireDifferences(reflect.ValueOf(zero), reflect.ValueOf(decoded), fmt.Sprintf("%T", zero)) {
				t.Errorf("zero value: %s (wire %s)", difference, encoded)
			}
			filled := reflect.New(reflect.TypeOf(zero)).Elem()
			fillDeep(t, filled, 1, 0)
			value := filled.Interface()
			switch filledValue := value.(type) {
			case DirectoryEntry: // the size is only sent for the files
				filledValue.Type = DirectoryEntryFile
				value = filledValue
			case RSSItem: // a feed or a folder, not both
				filledValue.Folder = nil
				value = filledValue
			}
			decoded, encoded = wireRoundTrip(t, value)
			for _, difference := range wireDifferences(reflect.ValueOf(value), reflect.ValueOf(decoded), fmt.Sprintf("%T", value)) {
				t.Errorf("filled value: %s (wire %.300s)", difference, encoded)
			}
		}
	})
	t.Run("torrent_list_files_and_trackers", func(t *testing.T) {
		var ti TorrentInfo
		if err := json.Unmarshal([]byte(offlineTorrentInfoDetails531Payload), &ti); err != nil {
			t.Fatalf("decoding torrent infos: %v", err)
		}
		if len(ti.Files) != 2 || ti.Files[0].Name != "Sintel/Sintel.de.srt" || ti.Files[0].Size.Bytes() != 1652 || ti.Files[1].Index != 1 ||
			ti.Files[0].Priority != FilePriorityNormal || !slices.Equal(ti.Files[0].PieceRange, []int{0, 0}) {
			t.Errorf("files not decoded: %+v", ti.Files)
		}
		if len(ti.Trackers) != 2 || ti.Trackers[0].URL != "udp://tracker.leechers-paradise.org:6969" || ti.Trackers[1].Tier != 1 ||
			ti.Trackers[0].Status != TorrentTrackerNotContacted || ti.Trackers[0].Endpoints == nil || !ti.Trackers[0].NextAnnounce.IsZero() {
			t.Errorf("trackers not decoded: %+v", ti.Trackers)
		}
		// every key is encoded back with the same value (files lack is_seed, which only the files endpoint sends)
		var payload map[string]any
		if err := json.Unmarshal([]byte(offlineTorrentInfoDetails531Payload), &payload); err != nil {
			t.Fatalf("decoding payload as a map: %v", err)
		}
		encoded := encodedKeys(t, ti)
		for _, syncOnly := range []string{"has_tracker_warning", "has_tracker_error", "has_other_announce_error"} {
			delete(encoded, syncOnly) // only sent by sync/maindata
		}
		for _, file := range encoded["files"].([]any) {
			delete(file.(map[string]any), "is_seed")
		}
		for i, tracker := range encoded["trackers"].([]any) {
			// an empty endpoints list is omitted
			if _, found := tracker.(map[string]any)["endpoints"]; !found && len(ti.Trackers[i].Endpoints) == 0 {
				tracker.(map[string]any)["endpoints"] = []any{}
			}
		}
		compareWireMaps(t, "torrent list with files and trackers", encoded, payload)
		// qBittorrent 5.1 trackers: no announce times nor endpoints
		var trackers []TorrentTracker
		if err := json.Unmarshal([]byte(offlineTorrentTrackers512Payload), &trackers); err != nil {
			t.Fatalf("decoding v5.1.2 trackers: %v", err)
		}
		if len(trackers) != 2 || trackers[0].Endpoints != nil || trackers[0].Updating || !trackers[0].NextAnnounce.IsZero() || trackers[1].NumPeers != -1 {
			t.Errorf("v5.1.2 trackers not decoded: %+v", trackers)
		}
		// through the delta: absent keys stay nil, present ones are copied
		var delta TorrentInfoDelta
		if err := json.Unmarshal([]byte(`{"name":"x"}`), &delta); err != nil || delta.Files != nil || delta.Trackers != nil {
			t.Errorf("delta without files / trackers: %+v (err: %v)", delta, err)
		}
		var copied TorrentInfo
		ti.delta().ApplyTo(&copied)
		if !reflect.DeepEqual(copied.Files, ti.Files) || !reflect.DeepEqual(copied.Trackers, ti.Trackers) {
			t.Errorf("files / trackers through the delta: %+v", copied)
		}
		// the filters
		filters := TorrentListFilters{Private: Bool(false), IncludeFiles: Bool(true), IncludeTrackers: Bool(true)}.getLowLevelRepr()
		if filters["private"] != "false" || filters["includeFiles"] != "true" || filters["includeTrackers"] != "true" || len(filters) != 3 {
			t.Errorf("list filters: %v", filters)
		}
	})

	t.Run("torrent_metadata_payloads", func(t *testing.T) {
		var parsed []TorrentMetadata
		if err := json.Unmarshal([]byte(offlineParseMetadata531Payload), &parsed); err != nil {
			t.Fatalf("decoding parsed metadata: %v", err)
		}
		if len(parsed) != 1 {
			t.Fatalf("expected 1 metadata, got %d", len(parsed))
		}
		meta := parsed[0]
		if meta.Hash != "08ada5a7a6183aae1e09d831df6748d566095a10" || meta.InfohashV1 != meta.Hash || meta.InfohashV2 != "" || meta.Info == nil ||
			meta.Info.Name != "Sintel" || meta.Info.TotalSize.Bytes() != 129302391 || meta.Info.PieceSize.Bytes() != 131072 || meta.Info.PiecesNum != 987 ||
			meta.Info.Private || len(meta.Info.Files) != 11 || len(meta.Trackers) != 8 || meta.Trackers[7].Tier != 7 ||
			len(meta.WebSeeds) != 1 || meta.WebSeeds[0].String() != "https://webtorrent.io/torrents/" ||
			meta.CreationDate != time.Unix(1490916637, 0) || meta.CreatedBy != "WebTorrent <https://webtorrent.io>" || meta.Comment != meta.CreatedBy {
			t.Errorf("parsed metadata not decoded: %+v (info %+v)", meta, meta.Info)
		}
		for _, file := range meta.Info.Files {
			want := FilePriorityNormal
			if strings.HasSuffix(file.Path, ".srt") {
				want = FilePriorityIgnored
			}
			if file.Priority == nil || *file.Priority != want || file.Size == 0 {
				t.Errorf("file %s: priority %v, size %v", file.Path, file.Priority, file.Size)
			}
		}
		if magnet := meta.MagnetURI(); magnet == nil || magnet.String() != "magnet:?xt=urn:btih:08ada5a7a6183aae1e09d831df6748d566095a10&dn=Sintel" {
			t.Errorf("MagnetURI: %v", magnet)
		}
		for _, tc := range []struct {
			label, payload string
		}{
			{"parsed", offlineParseMetadata531Payload},
			{"fetched", "[" + offlineFetchMetadata531Payload + "]"},
			{"pending", "[" + offlineFetchPending531Payload + "]"},
			{"pending URL", "[" + offlineFetchPendingURLPayload + "]"},
		} {
			var decoded []TorrentMetadata
			if err := json.Unmarshal([]byte(tc.payload), &decoded); err != nil {
				t.Fatalf("decoding %s metadata: %v", tc.label, err)
			}
			var sent []map[string]any
			if err := json.Unmarshal([]byte(tc.payload), &sent); err != nil {
				t.Fatalf("decoding %s payload as maps: %v", tc.label, err)
			}
			compareWireMaps(t, tc.label+" metadata", encodedKeys(t, decoded[0]), sent[0])
		}
		// retrieved from peers: no creation date nor tracker
		var fetched TorrentMetadata
		if err := json.Unmarshal([]byte(offlineFetchMetadata531Payload), &fetched); err != nil {
			t.Fatalf("decoding fetched metadata: %v", err)
		}
		if fetched.Info == nil || !fetched.CreationDate.IsZero() || fetched.Trackers == nil || len(fetched.Trackers) != 0 || len(fetched.Info.Files) != 3 || fetched.Info.Files[0].Priority != nil {
			t.Errorf("fetched metadata not decoded: %+v", fetched)
		}
		// still being retrieved: only the hashes, or nothing for a URL
		var pending, pendingURL TorrentMetadata
		if err := json.Unmarshal([]byte(offlineFetchPending531Payload), &pending); err != nil || pending.Info != nil || pending.Hash != fetched.Hash {
			t.Errorf("pending metadata: %+v (err: %v)", pending, err)
		}
		if magnet := pending.MagnetURI(); magnet == nil || magnet.String() != "magnet:?xt=urn:btih:"+fetched.Hash {
			t.Errorf("pending MagnetURI: %v", magnet)
		}
		if err := json.Unmarshal([]byte(offlineFetchPendingURLPayload), &pendingURL); err != nil || pendingURL.Hash != "" || pendingURL.MagnetURI() != nil {
			t.Errorf("pending URL metadata: %+v (err: %v)", pendingURL, err)
		}
		// hybrid torrents: both hashes in the magnet URI
		hybrid := TorrentMetadata{InfohashV1: "aa", InfohashV2: "bb", Info: &TorrentMetadataInfo{Name: "a b"}}
		if magnet := hybrid.MagnetURI(); magnet.String() != "magnet:?xt=urn:btih:aa&xt=urn:btmh:1220bb&dn=a+b" || len(magnet.Query()["xt"]) != 2 {
			t.Errorf("hybrid MagnetURI: %v", magnet)
		}
	})

	t.Run("ssl_parameters_and_new_add_options", func(t *testing.T) {
		var empty TorrentSSLParameters
		if err := json.Unmarshal([]byte(`{"ssl_certificate":"","ssl_dh_params":"","ssl_private_key":""}`), &empty); err != nil || empty != (TorrentSSLParameters{}) {
			t.Errorf("empty SSL parameters: %+v (err: %v)", empty, err)
		}
		compareWireMaps(t, "SSL parameters", encodedKeys(t, empty), map[string]any{"ssl_certificate": "", "ssl_dh_params": "", "ssl_private_key": ""})
		params := TorrentSSLParameters{
			Certificate: "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n",
			PrivateKey:  "-----BEGIN RSA PRIVATE KEY-----\nAAAA\n-----END RSA PRIVATE KEY-----\n",
			DHParams:    "-----BEGIN DH PARAMETERS-----\nAAAA\n-----END DH PARAMETERS-----\n",
		}
		if err := params.validate(); err != nil {
			t.Errorf("valid SSL parameters: %v", err)
		}
		for _, invalid := range []TorrentSSLParameters{{}, {Certificate: params.Certificate, PrivateKey: params.PrivateKey}, {Certificate: params.DHParams, PrivateKey: params.PrivateKey, DHParams: params.DHParams}} {
			if err := invalid.validate(); err == nil {
				t.Errorf("invalid SSL parameters %+v: expected an error", invalid)
			}
		}
		fields := AddNewTorrentsOptions{
			FilePriorities: []FilePriority{FilePriorityMaximum, FilePriorityIgnored, FilePriorityHigh},
			Downloader:     String("plugin"),
			SSLParameters:  &params,
		}.getFormFields()
		want := [][2]string{{"filePriorities", "7,0,6"}, {"downloader", "plugin"}, {"ssl_certificate", params.Certificate}, {"ssl_private_key", params.PrivateKey}, {"ssl_dh_params", params.DHParams}}
		if !reflect.DeepEqual(fields, want) {
			t.Errorf("form fields: got %v, want %v", fields, want)
		}
		for _, invalid := range []AddNewTorrentsOptions{{FilePriorities: []FilePriority{2}}, {Downloader: String("")}, {SSLParameters: &TorrentSSLParameters{}}} {
			if err := invalid.validate(); err == nil {
				t.Errorf("invalid add options %+v: expected an error", invalid)
			}
		}
		magnet, _ := url.Parse("magnet:?xt=urn:btih:08ada5a7a6183aae1e09d831df6748d566095a10")
		c, _ := New(&url.URL{Scheme: "http", Host: "127.0.0.1:1"}, PasswordAuth("admin", "unused"))
		ctx := context.Background()
		if _, err := c.AddNewTorrents(ctx, nil, []*url.URL{magnet, magnet}, &AddNewTorrentsOptions{FilePriorities: []FilePriority{1}}); err == nil {
			t.Error("FilePriorities with 2 URLs: expected an error")
		}
		// tracker edits, web seeds, paths and file selectors are validated before any request
		for label, err := range map[string]error{
			"tracker edit without change": c.EditTorrentTracker(ctx, "h", "u", TorrentTrackerEdit{}),
			"tracker tier -1":             c.EditTorrentTracker(ctx, "h", "u", TorrentTrackerEdit{Tier: Int(-1)}),
			"web seed without host":       c.AddTorrentWebSeeds(ctx, "h", []*url.URL{{Scheme: "http", Path: "/a"}}),
			"web seed scheme":             c.RemoveTorrentWebSeeds(ctx, "h", []*url.URL{magnet}),
			"web seed separator":          c.AddTorrentWebSeeds(ctx, "h", []*url.URL{{Scheme: "http", Host: "a", RawQuery: "x=|"}}),
			"no web seed":                 c.AddTorrentWebSeeds(ctx, "h", nil),
			"nil web seed":                c.EditTorrentWebSeed(ctx, "h", nil, magnet),
			"empty save path":             c.SetTorrentSavePath(ctx, []string{"h"}, ""),
			"no tracker hash":             c.RemoveTorrentTrackers(ctx, nil, []string{"u"}),
		} {
			if err == nil {
				t.Errorf("%s: expected an error", label)
			}
		}
		if _, err := c.DownloadTorrentFile(ctx, "h", -1); err == nil {
			t.Error("negative file index: expected an error")
		}
		if _, err := c.DownloadTorrentFileByPath(ctx, "h", "7"); err == nil {
			t.Error("numeric file path: expected an error")
		}
		if _, err := c.FetchTorrentMetadata(ctx, "  ", ""); err == nil {
			t.Error("empty metadata source: expected an error")
		}
		if _, err := c.ParseTorrentMetadata(ctx, nil); err == nil {
			t.Error("no metadata file: expected an error")
		}
		// directory content paths must be absolute on the server (Unix, Windows drive or UNC paths)
		for dirPath, absolute := range map[string]bool{
			"/": true, "/downloads": true, `C:\Users`: true, "D:/data": true, `\\server\share`: true, `\\server\share\dir`: true,
			"//server/share": true, "": false, "downloads": false, "./downloads": false, `\dir`: false, "C:": false,
		} {
			if _, err := directoryContentParameters(dirPath, ""); (err == nil) != absolute {
				t.Errorf("directory content path %q: error %v, absolute %v", dirPath, err, absolute)
			}
		}
		if _, err := c.GetDirectoryContent(ctx, "downloads", ""); err == nil || !strings.Contains(err.Error(), "absolute") {
			t.Errorf("relative directory content path: %v", err)
		}
	})

	t.Run("streamed_and_binary_bodies", func(t *testing.T) {
		const fileContent = "1\n00:00:01,000 --> 00:00:02,000\nHello\n"
		var requests []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseForm(); err != nil {
				t.Errorf("parsing form: %v", err)
			}
			requests = append(requests, r.Method+" "+r.URL.Path+"?"+r.Form.Encode())
			switch {
			case strings.HasSuffix(r.URL.Path, "/torrents/downloadFile") && r.FormValue("file") != "missing":
				w.Header().Set(contentTypeHeader, "application/x-subrip")
				_, _ = io.WriteString(w, fileContent)
			case strings.HasSuffix(r.URL.Path, "/torrents/export"):
				w.Header().Set(contentTypeHeader, "application/x-bittorrent")
				_, _ = io.WriteString(w, "d4:infod4:name1:aee")
			case strings.HasSuffix(r.URL.Path, "/torrents/count"):
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "42")
			case strings.HasSuffix(r.URL.Path, "/app/version"):
				// media type parameters (and case) do not matter
				w.Header().Set(contentTypeHeader, r.Header.Get("X-Test-Content-Type"))
				_, _ = io.WriteString(w, "v5.3.1")
			case strings.HasSuffix(r.URL.Path, "/app/buildInfo"):
				w.Header().Set(contentTypeHeader, r.Header.Get("X-Test-Content-Type"))
				_, _ = io.WriteString(w, `{"qt":"6.9.2","bitness":64}`)
			default:
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, "File not fully downloaded")
			}
		}))
		defer server.Close()
		serverURL, _ := url.Parse(server.URL)
		c, err := New(serverURL, PasswordAuth("admin", "unused"))
		if err != nil {
			t.Fatalf("creating client: %v", err)
		}
		ctx := context.Background()
		content, err := c.DownloadTorrentFile(ctx, "abc", 3)
		if err != nil {
			t.Fatalf("DownloadTorrentFile: %v", err)
		}
		data, err := io.ReadAll(content)
		if closeErr := content.Close(); err != nil || closeErr != nil || string(data) != fileContent {
			t.Errorf("streamed content: %q (read err: %v, close err: %v)", data, err, closeErr)
		}
		if content, err = c.DownloadTorrentFileByPath(ctx, "abc", "Sintel/Sintel.en.srt"); err != nil {
			t.Fatalf("DownloadTorrentFileByPath: %v", err)
		}
		content.Close()
		var httpErr HTTPError
		if _, err = c.downloadTorrentFile(ctx, "abc", "missing"); !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusConflict {
			t.Errorf("streamed error: %v", err)
		}
		if exported, err := c.ExportTorrent(ctx, "abc"); err != nil || string(exported) != "d4:infod4:name1:aee" {
			t.Errorf("ExportTorrent: %q (err: %v)", exported, err)
		}
		if count, err := c.GetTorrentCount(ctx); err != nil || count != 42 {
			t.Errorf("GetTorrentCount: %d (err: %v)", count, err)
		}
		for i, want := range []string{"POST /api/v2/torrents/downloadFile?file=3&hash=abc", "POST /api/v2/torrents/downloadFile?file=Sintel%2FSintel.en.srt&hash=abc"} {
			if requests[i] != want {
				t.Errorf("request %d: %s, want %s", i, requests[i], want)
			}
		}
		// the Content-Type is compared by media type: parameters and case are ignored
		typed, err := New(serverURL, NoAuth(), WithHTTPClient(&http.Client{Transport: headerTransport{header: "X-Test-Content-Type"}}))
		if err != nil {
			t.Fatalf("creating client: %v", err)
		}
		for _, contentType := range []string{"text/plain", "text/plain; charset=UTF-8", "text/plain; charset=utf-8", "Text/Plain;charset=\"utf-8\""} {
			if version, err := typed.GetApplicationVersion(context.WithValue(ctx, headerTransport{}, contentType)); err != nil || version != "v5.3.1" {
				t.Errorf("text Content-Type %q: %q (%v)", contentType, version, err)
			}
		}
		for _, contentType := range []string{"application/json", "application/json; charset=utf-8", "APPLICATION/JSON; charset=UTF-8"} {
			if info, err := typed.GetBuildInfo(context.WithValue(ctx, headerTransport{}, contentType)); err != nil || info.Qt != "6.9.2" {
				t.Errorf("JSON Content-Type %q: %+v (%v)", contentType, info, err)
			}
		}
		// a Content-Type the server never sends: not an answer of the API, a plain error (not an InternalError)
		for _, contentType := range []string{"text/html; charset=utf-8", "", "; charset=utf-8", "application/xml"} {
			var internal InternalError
			if _, err := typed.GetBuildInfo(context.WithValue(ctx, headerTransport{}, contentType)); err == nil || errors.As(err, &internal) ||
				!strings.Contains(err.Error(), "not a qBittorrent API response") {
				t.Errorf("unsupported Content-Type %q: expected a plain error, got %v", contentType, err)
			}
		}
	})

	t.Run("wave3b_payloads", func(t *testing.T) {
		// payloads captured live on qBittorrent 5.3.1 / 5.2.4
		roundTrip := func(t *testing.T, payload string, value any) {
			t.Helper()
			if err := json.Unmarshal([]byte(payload), value); err != nil {
				t.Fatalf("decoding %s: %v", payload, err)
			}
			encoded, err := json.Marshal(value)
			if err != nil {
				t.Fatalf("encoding: %v", err)
			}
			var want, got any
			_ = json.Unmarshal([]byte(payload), &want)
			_ = json.Unmarshal(encoded, &got)
			if !reflect.DeepEqual(want, got) {
				t.Errorf("round trip: sent %s, encoded %s", payload, encoded)
			}
		}
		var limits SpeedLimits
		roundTrip(t, `{"alt_dl_limit":10240,"alt_up_limit":10240,"dl_limit":0,"up_limit":0}`, &limits)
		if !limits.DownloadLimit.IsUnlimited() || !limits.UploadLimit.IsUnlimited() || limits.AlternativeDownloadLimit.Bytes() != 10240 {
			t.Errorf("speed limits: %+v", limits)
		}
		var process ProcessInfo
		roundTrip(t, `{"launch_time":1795541017}`, &process)
		if process.LaunchTime.Unix() != 1795541017 {
			t.Errorf("process info: %+v", process)
		}
		var entries []DirectoryEntry
		roundTrip(t, `[{"creation_date":-1,"last_access_date":1795541017,"last_modification_date":1795541017,"name":"proc","type":"dir"},{"creation_date":1795535286,"last_access_date":1795535287,"last_modification_date":1789666341,"name":"sbom.txt","size":12345,"type":"file"}]`, &entries)
		if len(entries) != 2 || !entries[0].CreationDate.IsZero() || entries[0].Type != DirectoryEntryDir || entries[1].Size.Bytes() != 12345 || entries[1].Type != DirectoryEntryFile {
			t.Errorf("directory entries: %+v", entries)
		}
		var interfaces []NetworkInterface
		roundTrip(t, `[{"name":"lo","value":"lo"},{"name":"eth0","value":"eth0"}]`, &interfaces)
		if len(interfaces) != 2 || interfaces[1].ID != "eth0" {
			t.Errorf("network interfaces: %+v", interfaces)
		}
		var addresses []netip.Addr
		if err := json.Unmarshal([]byte(`["127.0.0.1","::1","172.17.0.6","fe80::1%eth0"]`), &addresses); err != nil || len(addresses) != 4 || !addresses[1].Is6() {
			t.Errorf("network interface addresses: %v (%v)", addresses, err)
		}
		// a session cookie is sent with expirationDate -1: zero time, and the key is omitted when sent back
		var cookie Cookie
		if err := json.Unmarshal([]byte(`{"domain":"example.org","expirationDate":-1,"name":"s","path":"/","value":"v"}`), &cookie); err != nil || !cookie.ExpirationDate.IsZero() {
			t.Fatalf("session cookie: %+v (%v)", cookie, err)
		}
		if encoded, _ := json.Marshal(cookie); strings.Contains(string(encoded), "expirationDate") {
			t.Errorf("session cookie encoded with an expiration date: %s", encoded)
		}
		// an empty (non nil) scan_dirs map is sent, a nil one is not
		if encoded, _ := json.Marshal(ApplicationPreferences{ScanDirs: &map[string]any{}}); string(encoded) != `{"scan_dirs":{}}` {
			t.Errorf("empty scan_dirs: %s", encoded)
		}
		if encoded, _ := json.Marshal(ApplicationPreferences{}); string(encoded) != `{}` {
			t.Errorf("unset scan_dirs: %s", encoded)
		}
	})

	t.Run("torrent_creator_payloads", func(t *testing.T) {
		// captured live: qBittorrent 5.0.0 (Qt::TextDate strings, libtorrent 1.2 keys) and 5.3.1 (Unix timestamps)
		var old []TorrentCreatorTask
		if err := json.Unmarshal([]byte(`[{"comment":"hi","optimizeAlignment":true,"paddedFileSizeLimit":-1,"pieceSize":16384,"private":false,"source":"hi","sourcePath":"/downloads/creator/qbtapi-src.bin","status":"Finished","taskID":"486a19a2-251e-415c-8658-db741bf5866f","timeAdded":"Tue Nov 24 17:37:49 2026","timeFinished":"Tue Nov 24 17:37:49 2026","timeStarted":"Tue Nov 24 17:37:49 2026","trackers":[""],"urlSeeds":[""]}]`), &old); err != nil {
			t.Fatalf("decoding 5.0 task: %v", err)
		}
		want := time.Date(2026, time.November, 24, 17, 37, 49, 0, time.UTC)
		if len(old) != 1 || old[0].Status != TorrentCreatorTaskFinished || !old[0].TimeAdded.Equal(want) || !old[0].TimeFinished.Equal(want) ||
			old[0].PieceSize.Bytes() != 16384 || old[0].OptimizeAlignment == nil || old[0].Format != nil || old[0].IgnoreDotfiles != nil {
			t.Errorf("5.0 task: %+v", old)
		}
		const payload = `{"errorMessage":"Create new torrent file failed.","format":"hybrid","ignoreDotfiles":true,"pieceSize":0,"private":false,"sourcePath":"/nope","status":"Failed","taskID":"dc5998b9-bc33-44fd-a14d-bb057dcb3ede","timeAdded":1795541859,"timeFinished":1795541859,"timeStarted":1795541859,"trackers":[""],"urlSeeds":[""]}`
		var task TorrentCreatorTask
		if err := json.Unmarshal([]byte(payload), &task); err != nil {
			t.Fatalf("decoding 5.3 task: %v", err)
		}
		if task.Status != TorrentCreatorTaskFailed || task.TimeStarted.Unix() != 1795541859 || task.Format == nil || *task.Format != TorrentFormatHybrid || task.IgnoreDotfiles == nil {
			t.Errorf("5.3 task: %+v", task)
		}
		if task.Trackers != nil || old[0].Trackers != nil {
			t.Errorf("tasks without tracker ([\"\"] on the wire): trackers %v / %v, want nil", task.Trackers, old[0].Trackers)
		}
		encoded, _ := json.Marshal(task)
		var sent, got map[string]any
		_ = json.Unmarshal([]byte(payload), &sent)
		_ = json.Unmarshal(encoded, &got)
		delete(sent, "trackers") // [""] (no tracker) decodes to nil, not encoded
		if !reflect.DeepEqual(sent, got) {
			t.Errorf("5.3 task round trip: %s", encoded)
		}
		// a queued task has no start / finish time: the keys are omitted
		if encoded, _ = json.Marshal(TorrentCreatorTask{ID: "x", Status: TorrentCreatorTaskQueued, TimeAdded: want}); bytes.Contains(encoded, []byte("timeStarted")) {
			t.Errorf("queued task encoded with a start time: %s", encoded)
		}
	})

	t.Run("auth_validation_and_printing", func(t *testing.T) {
		endpoint := &url.URL{Scheme: "http", User: url.UserPassword("urluser", "urlsecret"), Host: "127.0.0.1:1"}
		for _, invalid := range []Auth{{}, PasswordAuth("", "secret"), PasswordAuth("admin", ""), BasicAuth("ad:min", "secret"),
			BasicAuth("admin", ""), APIKeyAuth(""), APIKeyAuth("qbt_ key")} {
			if _, err := New(endpoint, invalid); err == nil {
				t.Errorf("New with %v: expected an error", invalid)
			}
		}
		for _, auth := range []Auth{PasswordAuth("admin", "pa55word"), BasicAuth("admin", "pa55word"), APIKeyAuth("qbt_s3cretkey"), NoAuth()} {
			c, err := New(endpoint, auth)
			if err != nil {
				t.Fatalf("New with %v: %v", auth, err)
			}
			for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
				for _, value := range []any{auth, c} {
					if printed := fmt.Sprintf(format, value); strings.Contains(printed, "pa55word") || strings.Contains(printed, "s3cretkey") || strings.Contains(printed, "urlsecret") {
						t.Errorf("%s of %T reveals a secret: %s", format, value, printed)
					}
				}
			}
		}
	})

	t.Run("concurrent_client", func(t *testing.T) {
		// a fake server: cookie sessions opened by auth/login (expired on demand), Basic credentials and a
		// rotating API key
		var (
			lock          sync.Mutex
			sessions      = map[string]bool{}
			logins        int
			apiKey        = "qbt_key0"
			rotation      int
			savePathCalls int
		)
		authenticated := func(r *http.Request) bool {
			lock.Lock()
			defer lock.Unlock()
			if cookie, err := r.Cookie("SID"); err == nil && sessions[cookie.Value] {
				return true
			}
			if user, password, ok := r.BasicAuth(); ok {
				return user == "admin" && password == "secret"
			}
			return r.Header.Get("Authorization") == "Bearer "+apiKey
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/auth/login"):
				if r.PostFormValue("username") != "admin" || r.PostFormValue("password") != "secret" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				lock.Lock()
				logins++
				sid := fmt.Sprintf("sid%d", logins)
				sessions[sid] = true
				lock.Unlock()
				http.SetCookie(w, &http.Cookie{Name: "SID", Value: sid, Path: "/"})
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "Ok.")
			case !authenticated(r):
				// what qBittorrent answers to a request without a valid session (ForbiddenHTTPError())
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, "Forbidden")
			case strings.HasSuffix(r.URL.Path, "/torrents/setSavePath"):
				// an AccessDenied API error: a 403 that a login does not fix
				lock.Lock()
				savePathCalls++
				lock.Unlock()
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, "Cannot write to directory")
			case strings.HasSuffix(r.URL.Path, "/app/rotateAPIKey"):
				time.Sleep(time.Millisecond) // widen the window between the rotation and the answer
				lock.Lock()
				rotation++
				apiKey = fmt.Sprintf("qbt_key%d", rotation)
				key := apiKey
				lock.Unlock()
				w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
				_, _ = fmt.Fprintf(w, `{"apiKey":%q}`, key)
			default:
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "v5.3.1")
			}
		}))
		defer server.Close()
		serverURL, _ := url.Parse(server.URL)
		ctx := context.Background()
		hammer := func(c *Client, workers, requests int) (failures []error) {
			var (
				wg       sync.WaitGroup
				failLock sync.Mutex
				start    = make(chan struct{})
			)
			for range workers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					for range requests {
						if _, err := c.GetApplicationVersion(ctx); err != nil {
							failLock.Lock()
							failures = append(failures, err)
							failLock.Unlock()
						}
					}
				}()
			}
			close(start)
			wg.Wait()
			return
		}

		// password: every round expires the sessions, the concurrent 403s trigger exactly one login
		c, err := New(serverURL, PasswordAuth("admin", "secret"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		for round := 1; round <= 5; round++ {
			lock.Lock()
			clear(sessions)
			lock.Unlock()
			if failures := hammer(c, 32, 5); len(failures) != 0 {
				t.Fatalf("round %d: %d failed requests, first: %v", round, len(failures), failures[0])
			}
			lock.Lock()
			if logins != round {
				t.Errorf("round %d: %d logins in total, want %d", round, logins, round)
			}
			lock.Unlock()
		}

		// a 403 with a message (AccessDenied) is returned as is: no login, no replay
		err = c.SetTorrentSavePath(ctx, []string{"0123456789abcdef0123456789abcdef01234567"}, "/")
		var denied HTTPError
		if !errors.As(err, &denied) || denied.StatusCode != http.StatusForbidden || denied.Message != "Cannot write to directory" {
			t.Errorf("SetTorrentSavePath (access denied): expected the 403 HTTPError of the server, got %v", err)
		}
		lock.Lock()
		if logins != 5 || savePathCalls != 1 {
			t.Errorf("access denied 403: %d logins (want 5) and %d setSavePath requests (want 1)", logins, savePathCalls)
		}
		lock.Unlock()

		// basic: the header on every concurrent request, no login
		basic, err := New(serverURL, BasicAuth("admin", "secret"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if failures := hammer(basic, 32, 5); len(failures) != 0 {
			t.Errorf("basic: %d failed requests, first: %v", len(failures), failures[0])
		}

		// API key: rotations while other goroutines use the key; only requests sent with the old key while it
		// was being replaced may fail (403), and the client ends up with the server key
		keyClient, err := New(serverURL, APIKeyAuth("qbt_key0"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		var (
			wg       sync.WaitGroup
			failures []error
		)
		wg.Add(1)
		go func() {
			defer wg.Done()
			failures = hammer(keyClient, 16, 20)
		}()
		for range 10 {
			if _, err := keyClient.RotateAPIKey(ctx); err != nil {
				t.Errorf("RotateAPIKey: %v", err)
			}
		}
		// concurrent rotations are serialized: each one authenticates with the key of the previous one and
		// the client ends up with the last key the server generated
		var rotations sync.WaitGroup
		for range 8 {
			rotations.Add(1)
			go func() {
				defer rotations.Done()
				for range 5 {
					if _, err := keyClient.RotateAPIKey(ctx); err != nil {
						t.Errorf("RotateAPIKey (concurrent): %v", err)
					}
				}
			}()
		}
		rotations.Wait()
		wg.Wait()
		for _, err := range failures {
			if !isHTTPStatus(err, http.StatusForbidden) {
				t.Errorf("API key: unexpected failure %v", err)
			}
		}
		lock.Lock()
		serverKey := apiKey
		lock.Unlock()
		if keyClient.currentAPIKey() != serverKey || serverKey != "qbt_key50" {
			t.Errorf("client key %q, server key %q", keyClient.currentAPIKey(), serverKey)
		}
		if failures = hammer(keyClient, 16, 5); len(failures) != 0 {
			t.Errorf("API key after the rotations: %d failed requests, first: %v", len(failures), failures[0])
		}
		lock.Lock()
		defer lock.Unlock()
		if logins != 5 {
			t.Errorf("logins with basic auth or an API key: %d in total, want 5", logins)
		}
	})

	t.Run("rejected_login", func(t *testing.T) {
		// a fake server answering the logins as told by answer: "401" (qBittorrent ≥ 5.2 wrong credentials),
		// "fails" (qBittorrent ≤ 5.1), "ok", "slow" (answers after 300ms) or "drop" (closes the connection)
		var (
			lock     sync.Mutex
			logins   int
			answer   string
			sessions = map[string]bool{}
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			if !strings.HasSuffix(r.URL.Path, "/auth/login") {
				cookie, err := r.Cookie("SID")
				valid := err == nil && sessions[cookie.Value]
				lock.Unlock()
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				if !valid {
					w.WriteHeader(http.StatusForbidden)
					_, _ = io.WriteString(w, "Forbidden")
					return
				}
				_, _ = io.WriteString(w, "v5.3.1")
				return
			}
			logins++
			sid, mode := fmt.Sprintf("sid%d", logins), answer
			if mode == "ok" {
				sessions[sid] = true
			}
			lock.Unlock()
			switch mode {
			case "401":
				w.WriteHeader(http.StatusUnauthorized)
			case "fails":
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "Fails.")
			case "slow":
				time.Sleep(300 * time.Millisecond)
				w.WriteHeader(http.StatusUnauthorized)
			case "drop":
				if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
					_ = conn.Close()
				}
			default:
				http.SetCookie(w, &http.Cookie{Name: "SID", Value: sid, Path: "/"})
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "Ok.")
			}
		}))
		defer server.Close()
		serverURL, _ := url.Parse(server.URL)
		ctx := context.Background()
		setAnswer := func(mode string) {
			lock.Lock()
			defer lock.Unlock()
			answer = mode
		}
		loginRequests := func() int {
			lock.Lock()
			defer lock.Unlock()
			return logins
		}
		expireSessions := func() {
			lock.Lock()
			defer lock.Unlock()
			clear(sessions)
		}
		isRejection := func(err error, mode string) bool {
			if mode == "401" {
				return isHTTPStatus(err, http.StatusUnauthorized)
			}
			return err != nil && strings.Contains(err.Error(), "Fails.")
		}

		for _, mode := range []string{"401", "fails"} {
			setAnswer(mode)
			before := loginRequests()
			c, err := New(serverURL, PasswordAuth("admin", "wrong"))
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			// concurrent requests needing a login: a single login request, its rejection shared
			var (
				wg    sync.WaitGroup
				start = make(chan struct{})
				errs  = make(chan error, 32)
			)
			for range 32 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					_, err := c.GetApplicationVersion(ctx)
					errs <- err
				}()
			}
			close(start)
			wg.Wait()
			close(errs)
			for err := range errs {
				if err == nil || !strings.Contains(err.Error(), "auto login failed") || !isRejection(err, mode) {
					t.Errorf("%s: concurrent request with rejected credentials: %v", mode, err)
				}
			}
			if sent := loginRequests() - before; sent != 1 {
				t.Errorf("%s: %d login requests for the concurrent requests, want 1", mode, sent)
			}
			// the later requests fail with the rejection, without any login request
			for range 3 {
				if _, err = c.GetApplicationVersion(ctx); !isRejection(err, mode) {
					t.Errorf("%s: request after the rejection: %v", mode, err)
				}
			}
			if sent := loginRequests() - before; sent != 1 {
				t.Errorf("%s: %d login requests after the rejection, want 1", mode, sent)
			}
			// an explicit Login always sends a request
			if err = c.Login(ctx); !isRejection(err, mode) {
				t.Errorf("%s: explicit Login with rejected credentials: %v", mode, err)
			}
			if sent := loginRequests() - before; sent != 2 {
				t.Errorf("%s: %d login requests after the explicit Login, want 2", mode, sent)
			}
			// the server now accepts the credentials: still no automatic login until a Login succeeds
			setAnswer("ok")
			if _, err = c.GetApplicationVersion(ctx); !isRejection(err, mode) {
				t.Errorf("%s: request before the successful Login: %v", mode, err)
			}
			if err = c.Login(ctx); err != nil {
				t.Fatalf("%s: Login: %v", mode, err)
			}
			if _, err = c.GetApplicationVersion(ctx); err != nil {
				t.Errorf("%s: request after the successful Login: %v", mode, err)
			}
			// the automatic logins are back
			expireSessions()
			if _, err = c.GetApplicationVersion(ctx); err != nil {
				t.Errorf("%s: request on an expired session after the successful Login: %v", mode, err)
			}
			if sent := loginRequests() - before; sent != 4 {
				t.Errorf("%s: %d login requests in total, want 4", mode, sent)
			}
		}

		// network and context errors are not kept: the next request logs in again
		before := loginRequests()
		c, err := New(serverURL, PasswordAuth("admin", "secret"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		setAnswer("drop")
		if _, err = c.GetApplicationVersion(ctx); err == nil || !strings.Contains(err.Error(), "auto login failed") || isHTTPStatus(err, http.StatusUnauthorized) {
			t.Errorf("login connection closed: %v", err)
		}
		setAnswer("slow")
		timeoutCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		_, err = c.GetApplicationVersion(timeoutCtx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("login past the context deadline: %v", err)
		}
		setAnswer("ok")
		if _, err = c.GetApplicationVersion(ctx); err != nil {
			t.Errorf("request after the network and context errors: %v", err)
		}
		if sent := loginRequests() - before; sent != 3 {
			t.Errorf("%d login requests after the network and context errors, want 3", sent)
		}
	})

	t.Run("torrent_peers_session_state", func(t *testing.T) {
		// a fake server keeping the single sync/torrentPeers state of a session (fakePeersSession)
		const (
			hashA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			hashB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		)
		peer := func(host string, port int, downloadSpeed float64) (address string, data map[string]any) {
			address = net.JoinHostPort(host, strconv.Itoa(port))
			data = map[string]any{"client": "qBittorrent/5.3.1", "ip": host, "port": float64(port), "dl_speed": downloadSpeed, "progress": 0.5}
			return
		}
		session := &fakePeersSession{torrents: map[string]map[string]map[string]any{hashA: {}, hashB: {}}}
		setPeer := func(hash, host string, port int, downloadSpeed float64) {
			session.lock.Lock()
			defer session.lock.Unlock()
			address, data := peer(host, port, downloadSpeed)
			session.torrents[hash][address] = data
		}
		removePeer := func(hash, host string, port int) {
			session.lock.Lock()
			defer session.lock.Unlock()
			delete(session.torrents[hash], net.JoinHostPort(host, strconv.Itoa(port)))
		}
		server := httptest.NewServer(session)
		defer server.Close()
		serverURL, _ := url.Parse(server.URL)
		c, err := New(serverURL, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		// checkState compares a merged state with the peers the server has
		checkState := func(label string, state TorrentPeers) {
			t.Helper()
			session.lock.Lock()
			defer session.lock.Unlock()
			truth := session.torrents[state.Hash]
			if len(state.Peers) != len(truth) {
				t.Errorf("%s: %d peers merged %v, the server has %d", label, len(state.Peers), slices.Sorted(maps.Keys(state.Peers)), len(truth))
			}
			for address, want := range truth {
				if got, found := state.Peers[address]; !found || got.IP != want["ip"] || float64(got.Port) != want["port"] ||
					float64(got.DownloadSpeed.ToBytes()) != want["dl_speed"] || got.Client != want["client"] {
					t.Errorf("%s: peer %s merged as %+v (found %v), the server has %v", label, address, got, found, want)
				}
			}
		}
		poll := func(label string, state *TorrentPeers, wantFull bool) {
			t.Helper()
			delta, err := c.SyncTorrentPeers(ctx, state)
			if err != nil {
				t.Fatalf("%s: SyncTorrentPeers: %v", label, err)
			}
			if delta.FullUpdate != wantFull {
				t.Errorf("%s: full update %v, want %v", label, delta.FullUpdate, wantFull)
			}
			checkState(label, *state)
		}

		// A has two peers, B none; each state is polled once (rid 0 restarts the response IDs: both get rid 1)
		setPeer(hashA, "198.51.100.1", 6881, 100)
		setPeer(hashA, "198.51.100.2", 6881, 200)
		stateA, stateB := TorrentPeers{Hash: hashA}, TorrentPeers{Hash: hashB}
		poll("A", &stateA, true)
		poll("B", &stateB, true)
		// a peer leaves A: a delta computed against the last response of the session (the one of B, without
		// peers) would keep it in the merged state of A
		removePeer(hashA, "198.51.100.1", 6881)
		poll("A after B", &stateA, true)
		poll("B after A", &stateB, true)
		// the same torrent polled again: deltas
		poll("B again", &stateB, false)
		setPeer(hashA, "198.51.100.2", 6881, 300)
		setPeer(hashA, "198.51.100.3", 51413, 50)
		poll("A after B again", &stateA, true)
		removePeer(hashA, "198.51.100.3", 51413)
		setPeer(hashA, "198.51.100.4", 6881, 10)
		poll("A again", &stateA, false)
		poll("A unchanged", &stateA, false)
		// a GetTorrentPeersDelta call or a failed poll comes in between: a full update
		if _, err = c.GetTorrentPeersDelta(ctx, hashA, stateA.RID); err != nil {
			t.Fatalf("GetTorrentPeersDelta: %v", err)
		}
		poll("A after GetTorrentPeersDelta", &stateA, true)
		unknown := TorrentPeers{Hash: "cccccccccccccccccccccccccccccccccccccccc"}
		if _, err = c.SyncTorrentPeers(ctx, &unknown); !isHTTPStatus(err, http.StatusNotFound) || unknown.RID != 0 || unknown.Peers != nil {
			t.Errorf("SyncTorrentPeers of an unknown torrent: %v (state %+v)", err, unknown)
		}
		poll("A after a failed poll", &stateA, true)
		poll("A steady", &stateA, false)

		// concurrent polls of several torrents (one state each, -race): the polls are serialized, every merged state
		// matches the server after each poll (a request sent while another one was in flight could get a delta
		// computed against the response of another torrent)
		hashes := []string{hashA, hashB, "dddddddddddddddddddddddddddddddddddddddd", "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"}
		states := make([]TorrentPeers, len(hashes))
		for i, hash := range hashes {
			states[i].Hash = hash
		}
		for round := range 20 {
			// between the rounds (no poll in flight) a peer of each torrent leaves and another one joins
			session.lock.Lock()
			for i, hash := range hashes {
				session.torrents[hash] = map[string]map[string]any{}
				for port := 7000 + round; port < 7002+round; port++ {
					address, data := peer(fmt.Sprintf("198.51.100.%d", 10+i), port, float64(10*round+i))
					session.torrents[hash][address] = data
				}
			}
			session.lock.Unlock()
			var wg sync.WaitGroup
			for i := range states {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for poll := range 3 {
						if _, err := c.SyncTorrentPeers(ctx, &states[i]); err != nil {
							t.Errorf("concurrent SyncTorrentPeers: %v", err)
							return
						}
						checkState(fmt.Sprintf("round %d, torrent %d, poll %d", round, i, poll), states[i])
					}
				}()
			}
			wg.Wait()
			for i := range states {
				checkState(fmt.Sprintf("round %d, torrent %d", round, i), states[i])
			}
		}
	})

	t.Run("http_client_not_modified", func(t *testing.T) {
		endpoint, _ := url.Parse("http://127.0.0.1:1")
		// http.DefaultClient (no jar): the Clients get their own jar, the default client is left untouched
		first, err := New(endpoint, NoAuth(), WithHTTPClient(http.DefaultClient))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		second, err := New(endpoint, NoAuth(), WithHTTPClient(http.DefaultClient))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if http.DefaultClient.Jar != nil || http.DefaultClient.CheckRedirect != nil {
			t.Error("New modified http.DefaultClient")
		}
		if first.client == http.DefaultClient || first.client.Jar == nil || second.client.Jar == nil || first.client.Jar == second.client.Jar {
			t.Errorf("Clients on a client without jar: jars %v and %v", first.client.Jar, second.client.Jar)
		}
		// the other settings are kept
		custom := &http.Client{Timeout: time.Minute, Transport: http.DefaultTransport}
		copied, err := New(endpoint, NoAuth(), WithHTTPClient(custom))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if custom.Jar != nil || copied.client.Timeout != time.Minute || copied.client.Transport != http.DefaultTransport || copied.client.CheckRedirect == nil {
			t.Errorf("copy of a custom client: %+v (original %+v)", copied.client, custom)
		}
		// a jar set by the caller is used as is: the Clients share it
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatalf("cookiejar.New: %v", err)
		}
		withJar := &http.Client{Jar: jar}
		third, err := New(endpoint, NoAuth(), WithHTTPClient(withJar))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		fourth, err := New(endpoint, NoAuth(), WithHTTPClient(withJar))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if third.client.Jar != jar || fourth.client.Jar != jar || withJar.CheckRedirect != nil {
			t.Error("a jar set by the caller is not used as is, or the client was modified")
		}
		// the default HTTP client of New: one jar per Client
		fifth, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		sixth, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if fifth.client.Jar == nil || fifth.client.Jar == sixth.client.Jar {
			t.Error("default HTTP clients sharing a jar")
		}
	})

	t.Run("redirects_refused", func(t *testing.T) {
		// target: where the redirects lead. It must receive no login: the credentials are never sent there
		var (
			lock           sync.Mutex
			targetRequests []string
			frontLogins    int
		)
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			targetRequests = append(targetRequests, r.Method+" "+r.URL.Path)
			lock.Unlock()
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			if strings.HasSuffix(r.URL.Path, "/auth/login") {
				w.WriteHeader(http.StatusUnauthorized) // e.g. a CSRF refusal: no rejection of the credentials
				return
			}
			_, _ = io.WriteString(w, "v5.3.1")
		}))
		defer target.Close()
		// an http → https style redirect of every request
		redirectAll := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+r.URL.RequestURI(), http.StatusMovedPermanently)
		}))
		defer redirectAll.Close()
		// a server whose session expired and whose login is redirected (307: the Go HTTP client would send the
		// credentials again to the target)
		redirectLogin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/auth/login") {
				lock.Lock()
				frontLogins++
				lock.Unlock()
				http.Redirect(w, r, target.URL+r.URL.RequestURI(), http.StatusTemporaryRedirect)
				return
			}
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "Forbidden")
		}))
		defer redirectLogin.Close()
		ctx := context.Background()
		newClient := func(front *httptest.Server, auth Auth, opts ...ClientOption) *Client {
			t.Helper()
			endpoint, _ := url.Parse(front.URL)
			c, err := New(endpoint, auth, opts...)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			return c
		}
		followAll := WithHTTPClient(&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return nil }})

		// refused, with an error naming the target
		if _, err := newClient(redirectAll, NoAuth()).GetApplicationVersion(ctx); err == nil ||
			!strings.Contains(err.Error(), "redirect to "+target.URL+"/api/v2/app/version refused") {
			t.Errorf("redirected request: %v", err)
		}
		// a CheckRedirect of the caller applies to the requests other than the logins
		if version, err := newClient(redirectAll, NoAuth(), followAll).GetApplicationVersion(ctx); err != nil || version != "v5.3.1" {
			t.Errorf("redirected request with a CheckRedirect following it: %q, %v", version, err)
		}
		// a redirected login: refused, not taken for a rejection of the credentials (the next request logs in
		// again), and the target never gets the credentials
		for _, opts := range [][]ClientOption{nil, {followAll}} {
			lock.Lock()
			frontLogins = 0
			lock.Unlock()
			c := newClient(redirectLogin, PasswordAuth("admin", "secret"), opts...)
			for range 2 {
				if _, err := c.GetApplicationVersion(ctx); err == nil || !strings.Contains(err.Error(), "auto login failed") ||
					!strings.Contains(err.Error(), "redirect to "+target.URL+"/api/v2/auth/login refused") || isHTTPStatus(err, http.StatusUnauthorized) {
					t.Errorf("redirected login (%d options): %v", len(opts), err)
				}
			}
			if err := c.Login(ctx); err == nil || isHTTPStatus(err, http.StatusUnauthorized) {
				t.Errorf("redirected explicit Login (%d options): %v", len(opts), err)
			}
			lock.Lock()
			if frontLogins != 3 {
				t.Errorf("redirected login (%d options): %d login requests, want 3 (no recorded rejection)", len(opts), frontLogins)
			}
			lock.Unlock()
		}
		lock.Lock()
		defer lock.Unlock()
		if !slices.Equal(targetRequests, []string{"GET /api/v2/app/version"}) {
			t.Errorf("requests received by the redirect target: %v, want only the one the caller CheckRedirect followed", targetRequests)
		}
	})

	t.Run("proxy_error_pages", func(t *testing.T) {
		// a reverse proxy replacing the error pages of the server by web pages (nginx error_page, a WAF)
		var (
			lock          sync.Mutex
			logins        int
			savePathCalls int
			sessions      = map[string]bool{}
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			defer lock.Unlock()
			errorPage := func() {
				w.Header().Set(contentTypeHeader, "text/html")
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, "<html><body><h1>403 Forbidden</h1></body></html>")
			}
			if strings.HasSuffix(r.URL.Path, "/auth/login") {
				logins++
				sid := fmt.Sprintf("sid%d", logins)
				sessions[sid] = true
				http.SetCookie(w, &http.Cookie{Name: "SID", Value: sid, Path: "/"})
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "Ok.")
				return
			}
			if cookie, err := r.Cookie("SID"); err != nil || !sessions[cookie.Value] {
				errorPage() // the "Forbidden" of a missing session, replaced
				return
			}
			switch {
			case strings.HasSuffix(r.URL.Path, "/torrents/setSavePath"):
				savePathCalls++
				errorPage() // the "Cannot write to directory" of the server, replaced
			case strings.HasSuffix(r.URL.Path, "/torrents/setDownloadPath"):
				// the AccessDenied 403 of the server, not replaced
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, "Cannot write to directory")
			default:
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "v5.3.1")
			}
		}))
		defer server.Close()
		serverURL, _ := url.Parse(server.URL)
		c, err := New(serverURL, PasswordAuth("admin", "secret"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		loginCount := func() int {
			lock.Lock()
			defer lock.Unlock()
			return logins
		}
		// a 403 web page: taken for a missing session, the client logs in and retries
		if version, err := c.GetApplicationVersion(ctx); err != nil || version != "v5.3.1" || loginCount() != 1 {
			t.Errorf("first request: %q, %v (%d logins)", version, err, loginCount())
		}
		lock.Lock()
		clear(sessions)
		lock.Unlock()
		if version, err := c.GetApplicationVersion(ctx); err != nil || version != "v5.3.1" || loginCount() != 2 {
			t.Errorf("request on an expired session: %q, %v (%d logins)", version, err, loginCount())
		}
		// a replaced AccessDenied: one login and one replay, then the 403 is returned
		var denied HTTPError
		err = c.SetTorrentSavePath(ctx, []string{"0123456789abcdef0123456789abcdef01234567"}, "/")
		if !errors.As(err, &denied) || denied.StatusCode != http.StatusForbidden || !strings.Contains(denied.Message, "<h1>403 Forbidden</h1>") {
			t.Errorf("replaced AccessDenied: %v", err)
		}
		lock.Lock()
		if logins != 3 || savePathCalls != 2 {
			t.Errorf("replaced AccessDenied: %d logins (want 3) and %d setSavePath requests (want 2)", logins, savePathCalls)
		}
		lock.Unlock()
		// the text/plain AccessDenied of the server: no login, no replay
		err = c.SetTorrentDownloadPath(ctx, []string{"0123456789abcdef0123456789abcdef01234567"}, "/")
		if !errors.As(err, &denied) || denied.StatusCode != http.StatusForbidden || denied.Message != "Cannot write to directory" || loginCount() != 3 {
			t.Errorf("AccessDenied: %v (%d logins, want 3)", err, loginCount())
		}
	})

	t.Run("web_page_answers", func(t *testing.T) {
		// an SSO portal (or the WebUI of a wrong path) answering every request with a 200 web page
		var (
			lock sync.Mutex
			page = "<html><body>Sign in</body></html>"
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			body := page
			lock.Unlock()
			w.Header().Set(contentTypeHeader, "text/html; charset=utf-8")
			_, _ = io.WriteString(w, body)
		}))
		defer server.Close()
		serverURL, _ := url.Parse(server.URL)
		c, err := New(serverURL, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		isWebPageError := func(err error) bool {
			var internal InternalError
			return err != nil && !errors.As(err, &internal) && strings.Contains(err.Error(), "web page")
		}
		// the calls without output used to succeed
		if err = c.StopTorrents(ctx, []string{AllTorrents}); !isWebPageError(err) {
			t.Errorf("StopTorrents: %v", err)
		}
		if err = c.DeleteTorrents(ctx, []string{"0123456789abcdef0123456789abcdef01234567"}, true); !isWebPageError(err) {
			t.Errorf("DeleteTorrents: %v", err)
		}
		if err = c.CreateTags(ctx, []string{"tag"}); !isWebPageError(err) {
			t.Errorf("CreateTags: %v", err)
		}
		// typed, text and raw outputs
		if _, err = c.GetTags(ctx); !isWebPageError(err) {
			t.Errorf("GetTags: %v", err)
		}
		if _, err = c.GetApplicationVersion(ctx); !isWebPageError(err) {
			t.Errorf("GetApplicationVersion: %v", err)
		}
		if _, err = c.ExportTorrent(ctx, "0123456789abcdef0123456789abcdef01234567"); !isWebPageError(err) {
			t.Errorf("ExportTorrent: %v", err)
		}
		// a streamed download is handed over whatever its type (the file of a torrent can be a web page)
		content, err := c.DownloadTorrentFile(ctx, "0123456789abcdef0123456789abcdef01234567", 0)
		if err != nil {
			t.Fatalf("DownloadTorrentFile: %v", err)
		}
		data, err := io.ReadAll(content)
		if closeErr := content.Close(); err != nil || closeErr != nil || string(data) != page {
			t.Errorf("streamed web page: %q (%v, %v)", data, err, closeErr)
		}
		// an empty body is not refused by a call without output
		lock.Lock()
		page = ""
		lock.Unlock()
		if err = c.StopTorrents(ctx, []string{AllTorrents}); err != nil {
			t.Errorf("StopTorrents (empty web page): %v", err)
		}
	})

	t.Run("connection_reuse", func(t *testing.T) {
		// bodies left unread (the end of a chunked body after json.Decoder, a body without output, the end of a
		// long error) are read before closing: the connection is reused (Go 1.24 drops it otherwise)
		var connections atomic.Int64
		tags := `[` + strings.TrimSuffix(strings.Repeat(`"0123456789abcdef",`, 500), ",") + `]`
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// chunked: written in two flushed parts
			chunked := func(contentType string, status int, body string, gzipped bool) {
				w.Header().Set(contentTypeHeader, contentType)
				var output io.Writer = w
				var compressor *gzip.Writer
				if gzipped {
					w.Header().Set("Content-Encoding", "gzip")
					compressor = gzip.NewWriter(w)
					output = compressor
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(output, body[:len(body)/2])
				if compressor != nil {
					_ = compressor.Flush()
				}
				w.(http.Flusher).Flush()
				_, _ = io.WriteString(output, body[len(body)/2:])
				if compressor != nil {
					_ = compressor.Close()
				}
			}
			switch {
			case strings.HasSuffix(r.URL.Path, "/torrents/tags"):
				chunked(contentTypeHeaderJSON, http.StatusOK, tags, false)
			case strings.HasSuffix(r.URL.Path, "/torrents/categories"):
				chunked(contentTypeHeaderJSON, http.StatusOK, `{"c":{"name":"c","savePath":"/c"}}`+"\n", true)
			case strings.HasSuffix(r.URL.Path, "/torrents/createTags"):
				chunked(contentTypeHeaderTextPlainUTF8, http.StatusOK, "Ok.", false)
			case strings.HasSuffix(r.URL.Path, "/torrents/rename"):
				chunked(contentTypeHeaderTextPlainUTF8, http.StatusConflict, strings.Repeat("x", httpErrorMessageMaxSize+1000), false)
			default:
				chunked(contentTypeHeaderTextPlainUTF8, http.StatusOK, "v5.3.1", false)
			}
		}))
		server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
			if state == http.StateNew {
				connections.Add(1)
			}
		}
		server.Start()
		defer server.Close()
		serverURL, _ := url.Parse(server.URL)
		c, err := New(serverURL, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		for range 10 {
			if list, err := c.GetTags(ctx); err != nil || len(list) != 500 {
				t.Fatalf("GetTags: %d tags, %v", len(list), err)
			}
			if categories, err := c.GetCategories(ctx); err != nil || categories["c"].SavePath != "/c" {
				t.Fatalf("GetCategories (gzip): %v, %v", categories, err)
			}
			if err = c.CreateTags(ctx, []string{"tag"}); err != nil {
				t.Fatalf("CreateTags: %v", err)
			}
			if err = c.RenameTorrent(ctx, "0123456789abcdef0123456789abcdef01234567", "name"); !isHTTPStatus(err, http.StatusConflict) {
				t.Fatalf("RenameTorrent: %v", err)
			}
			if _, err = c.GetApplicationVersion(ctx); err != nil {
				t.Fatalf("GetApplicationVersion: %v", err)
			}
		}
		if count := connections.Load(); count != 1 {
			t.Errorf("%d connections for 50 sequential requests, want 1", count)
		}
	})

	t.Run("names_with_list_separators", func(t *testing.T) {
		var requests atomic.Int64
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
		}))
		defer server.Close()
		serverURL, _ := url.Parse(server.URL)
		c, err := New(serverURL, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		hashes := []string{"0123456789abcdef0123456789abcdef01234567"}
		magnet, _ := url.Parse("magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567")
		for name, call := range map[string]func() error{
			// a category with a line break could never be deleted (removeCategories splits on "\n")
			"CreateCategory (\\n)": func() error { return c.CreateCategory(ctx, "a\nb", nil) },
			"CreateCategory (\\r)": func() error { return c.CreateCategory(ctx, "a\rb", nil) },
			"EditCategory":         func() error { return c.EditCategory(ctx, "a\nb", &CategoryOptions{SavePath: String("/a")}) },
			"DeleteCategories":     func() error { return c.DeleteCategories(ctx, []string{"a", "b\nc"}) },
			// the server splits the tag lists on "," (a tag can not contain it)
			"CreateTags":        func() error { return c.CreateTags(ctx, []string{"a", "b,c"}) },
			"DeleteTags":        func() error { return c.DeleteTags(ctx, []string{"a", "b,c"}) },
			"AddTorrentTags":    func() error { return c.AddTorrentTags(ctx, hashes, []string{"a", "b,c"}) },
			"RemoveTorrentTags": func() error { return c.RemoveTorrentTags(ctx, hashes, []string{"a", "b,c"}) },
			"SetTorrentTags":    func() error { return c.SetTorrentTags(ctx, hashes, []string{"a", "b,c"}) },
			"AddNewTorrents": func() error {
				_, err := c.AddNewTorrents(ctx, nil, []*url.URL{magnet}, &AddNewTorrentsOptions{Tags: []string{"a", "b,c"}})
				return err
			},
		} {
			if err := call(); err == nil {
				t.Errorf("%s: expected an error", name)
			}
		}
		if count := requests.Load(); count != 0 {
			t.Errorf("%d requests sent with names containing a list separator, want none", count)
		}
		// a carriage return does not split the list of removeCategories
		if err = c.DeleteCategories(ctx, []string{"a\rb"}); err != nil || requests.Load() != 1 {
			t.Errorf("DeleteCategories with a carriage return: %v (%d requests)", err, requests.Load())
		}
	})

	t.Run("endpoint_query", func(t *testing.T) {
		// the query of the endpoint (e.g. a token of a reverse proxy) is kept on every request, before the
		// parameters sent in the query
		var (
			lock     sync.Mutex
			requests []string
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			form := ""
			if r.Header.Get(contentTypeHeader) == contentTypeHeaderFormURL {
				data, _ := io.ReadAll(r.Body)
				form = string(data)
			}
			lock.Lock()
			requests = append(requests, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery+" "+form)
			lock.Unlock()
			switch {
			case strings.HasSuffix(r.URL.Path, "/auth/login"):
				http.SetCookie(w, &http.Cookie{Name: "SID", Value: "s", Path: "/"})
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "Ok.")
			case strings.HasSuffix(r.URL.Path, "/sync/maindata"):
				w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
				_, _ = io.WriteString(w, `{"rid":1,"full_update":true}`)
			default:
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "Ok.")
			}
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL + "/qbt/?token=a%2Bb")
		c, err := New(endpoint, PasswordAuth("admin", "pa55"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		magnet, _ := url.Parse("magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567")
		if err = c.Login(ctx); err != nil {
			t.Fatalf("Login: %v", err)
		}
		if _, err = c.GetApplicationVersion(ctx); err != nil {
			t.Fatalf("GetApplicationVersion: %v", err)
		}
		if _, err = c.GetMainDataDelta(ctx, 0); err != nil {
			t.Fatalf("GetMainDataDelta: %v", err)
		}
		if err = c.CreateTags(ctx, []string{"t"}); err != nil {
			t.Fatalf("CreateTags: %v", err)
		}
		if _, err = c.AddNewTorrents(ctx, nil, []*url.URL{magnet}, nil); err != nil {
			t.Fatalf("AddNewTorrents: %v", err)
		}
		want := []string{
			"POST /qbt/api/v2/auth/login?token=a%2Bb password=pa55&username=admin",
			"GET /qbt/api/v2/app/version?token=a%2Bb ",
			"GET /qbt/api/v2/sync/maindata?token=a%2Bb&rid=0 ",
			"POST /qbt/api/v2/torrents/createTags?token=a%2Bb tags=t",
			"POST /qbt/api/v2/torrents/add?token=a%2Bb ",
		}
		lock.Lock()
		defer lock.Unlock()
		if !slices.Equal(requests, want) {
			t.Errorf("requests:\n got %q\nwant %q", requests, want)
		}
	})
}

// fakePeersSession emulates the sync/torrentPeers state the server keeps per session, whatever the torrent
// (synccontroller.cpp generateSyncData, qBittorrent 5.0 to 5.3): the last response and the last accepted one.
type fakePeersSession struct {
	lock         sync.Mutex
	torrents     map[string]map[string]map[string]any // the peers (by address) of each torrent: the server truth
	last         map[string]any                       // data of the last response, with its "rid"
	lastAccepted map[string]any
}

func (fps *fakePeersSession) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	fps.lock.Lock()
	defer fps.lock.Unlock()
	torrentPeers, found := fps.torrents[r.FormValue("hash")]
	if !found {
		w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "Not Found")
		return
	}
	peers := make(map[string]map[string]any, len(torrentPeers))
	for address, peer := range torrentPeers {
		peers[address] = maps.Clone(peer)
	}
	accepted, _ := strconv.Atoi(r.FormValue("rid"))
	lastID := 0
	if accepted > 0 {
		lastID, _ = fps.last["rid"].(int)
	}
	fullUpdate := true
	if lastID > 0 {
		if lastID == accepted {
			fps.lastAccepted = fps.last
		}
		if acceptedID, _ := fps.lastAccepted["rid"].(int); acceptedID == accepted {
			fullUpdate = false
		}
	}
	response := map[string]any{}
	if fullUpdate {
		fps.lastAccepted = nil
		response["full_update"] = true
		response["show_flags"] = false
		response["peers"] = peers
	} else {
		// processHash: compared with an empty list, the whole new list is sent (and nothing is removed)
		previous, _ := fps.lastAccepted["peers"].(map[string]map[string]any)
		changed := map[string]any{}
		var removed []string
		for address, peer := range peers {
			before, known := previous[address]
			if !known {
				changed[address] = peer
				continue
			}
			difference := map[string]any{}
			for key, value := range peer {
				if before[key] != value {
					difference[key] = value
				}
			}
			if len(difference) > 0 {
				changed[address] = difference
			}
		}
		for address := range previous {
			if _, still := peers[address]; !still {
				removed = append(removed, address)
			}
		}
		if len(changed) > 0 {
			response["peers"] = changed
		}
		if len(removed) > 0 {
			response["peers_removed"] = removed
		}
	}
	id := lastID%1000000 + 1
	fps.last = map[string]any{"rid": id, "show_flags": false, "peers": peers}
	response["rid"] = id
	w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
	_ = json.NewEncoder(w).Encode(response)
}

// headerTransport sets the request header named header to the string value of the request context under the
// key headerTransport{} (lets a fake server answer as each test case needs).
type headerTransport struct {
	header string
}

func (ht headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if value, ok := req.Context().Value(headerTransport{}).(string); ok {
		req = req.Clone(req.Context())
		req.Header.Set(ht.header, value)
	}
	return http.DefaultTransport.RoundTrip(req)
}

// wireTypes are the exported types the server sends (decoded from its JSON) with the library JSON encoding.
var wireTypes = []any{
	LogEntry{}, PeerLogEntry{}, BuildInfo{}, ApplicationPreferences{}, Cookie{}, ProcessInfo{}, DirectoryEntry{},
	NetworkInterface{}, SearchJob{}, SearchResults{}, SearchResult{}, SearchPluginCategory{}, SearchPlugin{},
	TorrentCreatorTask{}, RSSItem{}, RSSFeed{}, RSSArticle{}, RSSAutoDownloadingRule{}, RSSTorrentParams{},
	GlobalTransferInfo{}, SpeedLimits{}, MainDataDelta{}, ServerState{}, ServerStateDelta{}, TorrentInfoDelta{},
	CategoryDelta{}, TorrentPeersDelta{}, TorrentPeer{}, TorrentPeerDelta{}, TorrentInfo{},
	TorrentGenericProperties{}, TorrentTracker{}, TorrentTrackerEndpoint{}, AddNewTorrentsResult{}, TorrentWebSeed{},
	TorrentContent{}, AddTorrentPeersResult{}, Category{}, TorrentSSLParameters{}, TorrentMetadata{}, TorrentMetadataInfo{},
	TorrentMetadataFile{}, TorrentMetadataTracker{},
}

// fillDeep sets every exported field of value (recursively) to a non zero value that survives the wire
// conversions (whole bytes, whole minutes, Unix seconds, ...); seed makes the values distinct. Recursive
// types (RSS folders) are filled down to 3 nested structs.
func fillDeep(t *testing.T, value reflect.Value, seed, depth int) {
	t.Helper()
	seed %= 1000
	switch value.Interface().(type) {
	case time.Time:
		value.Set(reflect.ValueOf(time.Unix(int64(1700000000+seed), 0)))
		return
	case time.Duration:
		value.Set(reflect.ValueOf(time.Duration(seed+1) * time.Minute))
		return
	case Speed:
		value.Set(reflect.ValueOf(SpeedFromBytes(int64(1024 * (seed + 1)))))
		return
	case cunits.Bits:
		value.Set(reflect.ValueOf(cunits.ImportInBytes(float64(1024 * (seed + 1)))))
		return
	case url.URL:
		filled, _ := url.Parse(fmt.Sprintf("http://example.com/item%d?k=v", seed))
		value.Set(reflect.ValueOf(*filled))
		return
	case netip.Addr:
		value.Set(reflect.ValueOf(netip.AddrFrom4([4]byte{192, 0, 2, byte(seed)})))
		return
	}
	switch value.Kind() {
	case reflect.Struct:
		if depth >= 3 {
			return
		}
		for i := 0; i < value.NumField(); i++ {
			if value.Type().Field(i).IsExported() {
				fillDeep(t, value.Field(i), seed*31+i+1, depth+1)
			}
		}
	case reflect.Pointer:
		value.Set(reflect.New(value.Type().Elem()))
		fillDeep(t, value.Elem(), seed, depth)
	case reflect.Slice:
		value.Set(reflect.MakeSlice(value.Type(), 1, 1))
		fillDeep(t, value.Index(0), seed, depth)
	case reflect.Map:
		value.Set(reflect.MakeMap(value.Type()))
		key := reflect.New(value.Type().Key()).Elem()
		fillDeep(t, key, seed, depth)
		element := reflect.New(value.Type().Elem()).Elem()
		fillDeep(t, element, seed, depth)
		value.SetMapIndex(key, element)
	case reflect.Interface:
		value.Set(reflect.ValueOf(fmt.Sprintf("v%d", seed)))
	case reflect.Bool:
		value.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		value.SetInt(int64(seed%100 + 1))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		value.SetUint(uint64(seed%100 + 1))
	case reflect.Float64, reflect.Float32:
		value.SetFloat(float64(seed%100) + 0.5)
	case reflect.String:
		value.SetString(fmt.Sprintf("s%d", seed))
	default:
		t.Fatalf("fillDeep: unsupported %v", value.Type())
	}
}

// wireRoundTrip encodes value, decodes it into a new value of the same type and returns the result.
func wireRoundTrip(t *testing.T, value any) (decoded any, encoded []byte) {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("%T: encoding %+v: %v", value, value, err)
	}
	target := reflect.New(reflect.TypeOf(value))
	if err = json.Unmarshal(encoded, target.Interface()); err != nil {
		t.Fatalf("%T: decoding %s: %v", value, encoded, err)
	}
	decoded = target.Elem().Interface()
	return
}

// wireDifferences lists the paths where got differs from want (deeply, unexported fields excepted). The
// documented sentinel of the speed limits is not a difference: the server sends 0 for "unlimited", so a zero
// limit comes back as UnlimitedSpeedLimit().
func wireDifferences(want, got reflect.Value, path string) (differences []string) {
	if want.Type() == reflect.TypeOf(Speed{}) {
		if want.Interface().(Speed) == (Speed{}) && got.Interface().(Speed) == UnlimitedSpeedLimit() {
			return
		}
	}
	switch want.Kind() {
	case reflect.Struct:
		if want.Type() == reflect.TypeOf(time.Time{}) || want.Type() == reflect.TypeOf(netip.Addr{}) {
			break
		}
		for i := 0; i < want.NumField(); i++ {
			if want.Type().Field(i).IsExported() {
				differences = append(differences, wireDifferences(want.Field(i), got.Field(i), path+"."+want.Type().Field(i).Name)...)
			}
		}
		return
	case reflect.Pointer:
		if want.IsNil() != got.IsNil() {
			return []string{fmt.Sprintf("%s: nil %v, decoded back nil %v (%v)", path, want.IsNil(), got.IsNil(), got)}
		}
		if want.IsNil() {
			return
		}
		return wireDifferences(want.Elem(), got.Elem(), "*"+path)
	case reflect.Slice, reflect.Map:
		if want.IsNil() != got.IsNil() {
			return []string{fmt.Sprintf("%s: nil %v, decoded back nil %v (%v)", path, want.IsNil(), got.IsNil(), got)}
		}
		if want.Len() != got.Len() {
			return []string{fmt.Sprintf("%s: length %d, decoded back %d (%v)", path, want.Len(), got.Len(), got)}
		}
		if want.Kind() == reflect.Slice {
			for i := 0; i < want.Len(); i++ {
				differences = append(differences, wireDifferences(want.Index(i), got.Index(i), fmt.Sprintf("%s[%d]", path, i))...)
			}
			return
		}
		for _, key := range want.MapKeys() {
			if !got.MapIndex(key).IsValid() {
				differences = append(differences, fmt.Sprintf("%s[%v]: missing", path, key))
				continue
			}
			differences = append(differences, wireDifferences(want.MapIndex(key), got.MapIndex(key), fmt.Sprintf("%s[%v]", path, key))...)
		}
		return
	}
	if !reflect.DeepEqual(want.Interface(), got.Interface()) {
		differences = append(differences, fmt.Sprintf("%s: %v, decoded back %v", path, want.Interface(), got.Interface()))
	}
	return
}

// serverSecondDecoding does what the server does to each URL of a list it decodes twice:
// QUrl::fromPercentEncoding(url.toLatin1()) (toLatin1 turns a character outside Latin-1 into "?").
func serverSecondDecoding(value string) string {
	latin1 := make([]byte, 0, len(value))
	for _, r := range value {
		if r > 0xff {
			r = '?'
		}
		latin1 = append(latin1, byte(r))
	}
	decoded := make([]byte, 0, len(latin1))
	for i := 0; i < len(latin1); i++ {
		if latin1[i] == '%' && i+2 < len(latin1) {
			if b, err := strconv.ParseUint(string(latin1[i+1:i+3]), 16, 8); err == nil {
				decoded = append(decoded, byte(b))
				i += 2
				continue
			}
		}
		decoded = append(decoded, latin1[i])
	}
	return strings.ToValidUTF8(string(decoded), "�")
}
