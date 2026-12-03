package qbtapi

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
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

// writeServerError answers an error as qBittorrent does: the status, and its message (the status text when
// empty) as a text/plain body.
func writeServerError(w http.ResponseWriter, status int, message string) {
	if message == "" {
		message = http.StatusText(status)
	}
	w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
	w.WriteHeader(status)
	_, _ = io.WriteString(w, message)
}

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

// compareWireMaps compares an encoded value with the payload the server sent: null values and empty objects
// the server sent may be omitted (null, an empty map of items and absent are the same for the delta types: e.g.
// the peers of a full update without peers) and magnet URIs are only compared after url.URL normalization.
func compareWireMaps(t *testing.T, label string, encoded, sent map[string]any) {
	t.Helper()
	for key, want := range sent {
		got, found := encoded[key]
		object, isObject := want.(map[string]any)
		switch {
		case !found && (want == nil || (isObject && len(object) == 0)):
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
			field.Set(reflect.ValueOf([]TorrentContent{{Index: i, Path: fmt.Sprintf("f%d", i), Size: cunits.ImportInBytes(1024), Progress: 0.5,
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
		if !sintel.HasMetadata || magnet.HasMetadata || sintel.InfoHashV1 != sintel.Hash || sintel.RootPath != "/downloads/Sintel" ||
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
			ti.InfoHashV1 != ti.Hash || ti.InfoHashV2 != "" || ti.PieceSize.Bytes() != 131072 || ti.PiecesNum != 987 || ti.PiecesHave != 0 ||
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
		// E8 (round 9): the delta, isPrivate (the documented key) alone included
		for raw, want := range map[string]bool{`{"isPrivate":false}`: false, `{"isPrivate":true}`: true, `{"is_private":false}`: false, `{"private":true,"isPrivate":false}`: true} {
			var delta TorrentInfoDelta
			if err := json.Unmarshal([]byte(raw), &delta); err != nil || delta.Private == nil || *delta.Private != want {
				t.Errorf("TorrentInfoDelta %s: Private %v, %v; want %v", raw, delta.Private, err, want)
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
		if !props.CreationDate.IsZero() || !props.CompletionOn.IsZero() || !props.SeenComplete.IsZero() {
			t.Errorf("never/unknown timestamps should be zero: %v / %v / %v", props.CreationDate, props.CompletionOn, props.SeenComplete)
		}
		if props.PieceSize != 0 || props.TotalSize != 0 || props.PiecesNum != -1 {
			t.Errorf("metadata-less sizes: piece_size=%v total_size=%v pieces_num=%d", props.PieceSize, props.TotalSize, props.PiecesNum)
		}
		if !props.DownloadSpeedLimit.IsUnlimited() || !props.UploadSpeedLimit.IsUnlimited() {
			t.Errorf("limits of -1 should be unlimited: %v / %v", props.DownloadSpeedLimit, props.UploadSpeedLimit)
		}
		if props.DownloadSpeedAverage.IsUnlimited() || props.DownloadSpeedAverage.Bytes() != 0 || props.UploadSpeedAverage.IsUnlimited() || props.UploadSpeedAverage.Bytes() != 0 {
			t.Errorf("average speeds of -1 should be 0, not unlimited: %v / %v", props.DownloadSpeedAverage, props.UploadSpeedAverage)
		}
		if props.ETA != InfiniteETA {
			t.Errorf("ETA: got %v", props.ETA)
		}
		// keys not in the wiki
		if props.Hash != "dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c" || props.Name != "Big Buck Bunny" || props.InfoHashV1 != props.Hash ||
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
		if props.DownloadSpeedLimit.IsUnlimited() || props.DownloadSpeedLimit.Bytes() != 1048576 || !props.UploadSpeedLimit.IsUnlimited() ||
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
			{HTTPError{StatusCode: http.StatusUnauthorized, Message: "401 Unauthorized"}, "401 Unauthorized"}, // a proxy body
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
		var (
			logoutMessage atomic.Value // the message of the 403 answered to the logouts
			logins        atomic.Int64
		)
		logoutMessage.Store("Forbidden")
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/auth/logout"):
				writeServerError(w, http.StatusForbidden, logoutMessage.Load().(string))
			case strings.HasSuffix(r.URL.Path, "/auth/login"):
				logins.Add(1)
				writeServerError(w, http.StatusUnauthorized, "")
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
		// the 403 of a missing session: nothing to end, a success (A6: the README example panicked on it)
		if err = c.Logout(context.Background()); err != nil || logins.Load() != 0 {
			t.Errorf("logout without a session: got %v after %d logins, want no error and no login", err, logins.Load())
		}
		const banned = "Your IP address has been banned after too many failed authentication attempts."
		logoutMessage.Store(banned)
		err = c.Logout(context.Background())
		if !errors.As(err, &httpErr) || httpErr != (HTTPError{StatusCode: http.StatusForbidden, Message: banned}) || logins.Load() != 0 {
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
			*limits.ShareLimitAction != ShareLimitActionStop || limits.ShareLimitsMode != nil {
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
		if err := (AddNewTorrentsOptions{UploadSpeedLimit: &tooFast}).validate(); err == nil {
			t.Error("AddNewTorrentsOptions.UploadSpeedLimit above the server maximum: expected a validation error")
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
			ForceStart:       Bool(false),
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
		// E4: a second full update (a new session, a restarted server) replaces a state holding items, with new maps
		// (the maps before it keep the items it no longer has: a caller finds the removals there)
		apply := func(raw string) {
			var delta MainDataDelta
			if err := json.Unmarshal([]byte(raw), &delta); err != nil {
				t.Fatalf("decoding %s: %v", raw, err)
			}
			state.Apply(delta)
		}
		const hashA, hashB = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		apply(`{"rid":1,"full_update":true,"torrents":{"` + hashA + `":{"name":"a"}},"categories":{"c":{"name":"c","savePath":"/c"}},"tags":["t"],"trackers":{"http://t/announce":["` + hashA + `"]},"server_state":{"dl_info_speed":5}}`)
		before := state
		apply(`{"rid":1,"full_update":true,"torrents":{"` + hashB + `":{"name":"b"}},"server_state":{"connection_status":"connected"}}`)
		if _, found := state.Torrents[hashB]; !found || len(state.Torrents) != 1 || len(state.Categories) != 0 || len(state.Tags) != 0 ||
			len(state.Trackers) != 0 || state.ServerState.DownloadSpeed.ToBytes() != 0 {
			t.Errorf("second full update merged instead of replacing: %+v", state)
		}
		if _, found := before.Torrents[hashA]; !found || len(before.Torrents) != 1 || len(before.Categories) != 1 || len(before.Trackers) != 1 {
			t.Errorf("the maps of the state before the full update were modified: %+v", before)
		}
	})

	t.Run("sync_maindata_lost_answer", func(t *testing.T) {
		// B1: a response the server sent but the client did not get (the connection broken once the server processed
		// the request). The server computes the next deltas from it: qBittorrent ≤ 5.2 sends the torrent the lost
		// response added only with its later changes (emulated here: not at all). SyncMainData asks for a full update
		// after a failed poll, and its request is a POST: the Go HTTP client replays a GET whose answer it lost on a
		// reused connection, without any error, and the client would apply a delta computed from the lost response
		const hashA, hashB = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		var (
			lock               sync.Mutex
			torrents           = []string{hashA}
			snapshot           = map[string]bool{} // the torrents of the last response the server sent
			lastSent, accepted int
			lose               bool
			received           []string
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			defer lock.Unlock()
			rid, _ := strconv.Atoi(r.FormValue("rid"))
			received = append(received, fmt.Sprintf("%s rid=%d", r.Method, rid))
			if rid > 0 && rid == lastSent {
				accepted = rid
			}
			full := rid == 0 || rid != accepted
			if full {
				clear(snapshot)
			}
			items := map[string]any{}
			for _, hash := range torrents {
				if !snapshot[hash] {
					items[hash] = map[string]any{"name": "torrent " + hash[:1]}
					snapshot[hash] = true
				}
			}
			lastSent++
			body, _ := json.Marshal(map[string]any{"rid": lastSent, "full_update": full, "torrents": items})
			if lose {
				lose = false
				if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
					_ = conn.Close() // the answer is lost
				}
				return
			}
			w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
			_, _ = w.Write(body)
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		var state MainData
		if _, err = c.SyncMainData(ctx, &state); err != nil {
			t.Fatalf("first poll: %v", err)
		}
		lock.Lock()
		torrents, lose = append(torrents, hashB), true // a torrent added, the response carrying it lost
		lock.Unlock()
		_, lostErr := c.SyncMainData(ctx, &state)
		delta, err := c.SyncMainData(ctx, &state)
		if err != nil {
			t.Fatalf("poll after the lost answer: %v", err)
		}
		lock.Lock()
		defer lock.Unlock()
		if lostErr == nil || !delta.FullUpdate || state.Torrents[hashB].Name != "torrent b" || state.Torrents[hashA].Name != "torrent a" {
			t.Errorf("lost answer (error %v): full update %v, merged torrents %+v, requests %q", lostErr, delta.FullUpdate, state.Torrents, received)
		}
		if want := []string{"POST rid=0", "POST rid=1", "POST rid=0"}; !slices.Equal(received, want) {
			t.Errorf("requests %q, want %q", received, want)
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
		// C1: the server stores any int these preferences get (no range check), e.g. a -1 another client set: they
		// decode whatever the value, unknown values printed with their number
		const anyInts = `{"encryption":-1,"upload_slots_behavior":-2,"upload_choking_algorithm":300,"utp_tcp_mixed_mode":-1,"disk_io_type":70000,"disk_io_read_mode":-1,"disk_io_write_mode":-3}`
		var odd ApplicationPreferences
		if err := json.Unmarshal([]byte(anyInts), &odd); err != nil {
			t.Fatalf("decoding preferences with out of range enums: %v", err)
		}
		if odd.Encryption.String() != "Unknown (-1)" || *odd.UploadSlotsBehavior != -2 || *odd.UploadChokingAlgorithm != 300 ||
			*odd.UTPTCPMixedMode != -1 || *odd.DiskIOType != 70000 || *odd.DiskIOReadMode != -1 || *odd.DiskIOWriteMode != -3 {
			t.Errorf("out of range enums decoded as %#v", odd)
		}
		var oddSent map[string]any
		_ = json.Unmarshal([]byte(anyInts), &oddSent)
		if encoded := encodedKeys(t, odd); !reflect.DeepEqual(encoded, oddSent) {
			t.Errorf("out of range enums not encoded back as sent:\n got %v\nwant %v", encoded, oddSent)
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
			if rule.TorrentParams == nil || rule.TorrentParams.DownloadSpeedLimit == nil || !rule.TorrentParams.DownloadSpeedLimit.IsUnlimited() ||
				*rule.TorrentParams.InactiveSeedingTimeLimit != GlobalSeedingTimeLimit || rule.TorrentParams.Tags == nil {
				t.Errorf("%s: unexpected rule: %+v / %+v", version, rule, rule.TorrentParams)
			}
			switch version {
			case "5.3.1":
				if !rule.LastMatch.Equal(time.Date(2026, time.March, 4, 4, 6, 7, 0, time.UTC)) || rule.TorrentParams.Stopped != nil ||
					rule.TorrentParams.ContentLayout != nil || rule.TorrentParams.SeedMode == nil {
					t.Errorf("%s: unexpected rule: %+v", version, rule)
				}
			case "5.0.0":
				if !rule.LastMatch.IsZero() || !*rule.TorrentParams.Stopped || *rule.TorrentParams.SeedingTimeLimit != 90*time.Minute ||
					rule.TorrentParams.UploadSpeedLimit.Bytes() != 1048576 || *rule.TorrentParams.ContentLayout != ContentLayoutSubfolder || rule.TorrentParams.SkipChecking == nil {
					t.Errorf("%s: unexpected rule: %+v / %+v", version, rule, rule.TorrentParams)
				}
			}
			// the legacy keys (a part of torrentParams the servers repeat) are not encoded back
			var sentRule map[string]any
			_ = json.Unmarshal([]byte(rulePayload), &sentRule)
			for _, legacyKey := range []string{"savePath", "assignedCategory", "addPaused", "torrentContentLayout"} {
				delete(sentRule, legacyKey)
			}
			if encoded := encodedKeys(t, rule); !reflect.DeepEqual(encoded, sentRule) {
				t.Errorf("%s: rule not encoded back as sent:\n got %v\nwant %v", version, encoded, sentRule)
			}
		}
		// a rule built from scratch sends no torrent params (the server defaults) and no legacy key
		if raw := encodedKeys(t, RSSAutoDownloadingRule{Enabled: true, MustContain: "x"}); len(raw) != 11 || raw["torrentParams"] != nil || raw["lastMatch"] != "" ||
			raw["addPaused"] != nil || raw["savePath"] != nil {
			t.Errorf("encoded new rule: %v", raw)
		}
		// a rule without torrentParams (an old rules file): the legacy keys are read into TorrentParams as the
		// server reads them (rss_autodownloadrule.cpp AutoDownloadRule::fromJsonObject, every v5 version), and only
		// TorrentParams is encoded back; a null torrentParams is read as empty (the server defaults, legacy keys
		// ignored)
		for name, tc := range map[string]struct {
			payload string
			want    *RSSTorrentParams
		}{
			"legacy keys": {`{"enabled":true,"mustContain":"x","savePath":"/downloads/rss","assignedCategory":"tv","addPaused":true,"torrentContentLayout":"NoSubfolder"}`,
				&RSSTorrentParams{SavePath: String("/downloads/rss"), AutoTMM: Bool(false), Category: String("tv"), Stopped: Bool(true), ContentLayout: ContentLayoutNoSubfolder.Ptr()}},
			"empty legacy values": {`{"savePath":"","assignedCategory":"","addPaused":null,"torrentContentLayout":null}`,
				&RSSTorrentParams{SavePath: String(""), Category: String("")}},
			"createSubfolder true": {`{"addPaused":false,"createSubfolder":true}`,
				&RSSTorrentParams{Stopped: Bool(false), ContentLayout: ContentLayoutOriginal.Ptr()}},
			"createSubfolder false":                {`{"createSubfolder":false}`, &RSSTorrentParams{ContentLayout: ContentLayoutNoSubfolder.Ptr()}},
			"createSubfolder after the new key":    {`{"torrentContentLayout":"","createSubfolder":false}`, nil},
			"non string legacy values":             {`{"savePath":1,"addPaused":"yes"}`, nil},
			"addPaused alone":                      {`{"enabled":true,"addPaused":true}`, &RSSTorrentParams{Stopped: Bool(true)}}, // E7 (round 9)
			"no option":                            {`{"enabled":false}`, nil},
			"null torrentParams":                   {`{"savePath":"/downloads/rss","torrentParams":null}`, &RSSTorrentParams{}},
			"torrentParams beside the legacy keys": {`{"savePath":"/a","addPaused":true,"torrentParams":{"save_path":"/b","tags":[]}}`, &RSSTorrentParams{SavePath: String("/b"), Tags: []string{}}},
		} {
			var rule RSSAutoDownloadingRule
			if err := json.Unmarshal([]byte(tc.payload), &rule); err != nil {
				t.Fatalf("%s: decoding %s: %v", name, tc.payload, err)
			}
			if !reflect.DeepEqual(rule.TorrentParams, tc.want) {
				t.Errorf("%s: torrent params %+v, want %+v", name, rule.TorrentParams, tc.want)
			}
			encoded := encodedKeys(t, rule)
			for _, legacyKey := range []string{"savePath", "assignedCategory", "addPaused", "torrentContentLayout", "createSubfolder"} {
				if _, found := encoded[legacyKey]; found {
					t.Errorf("%s: legacy key %q encoded: %v", name, legacyKey, encoded)
				}
			}
			if _, found := encoded["torrentParams"]; found != (tc.want != nil) {
				t.Errorf("%s: torrentParams encoded: %v", name, encoded)
			}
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
			second.FileSize != 0 || !second.PubDate.IsZero() || second.NumSeeds != -1 {
			t.Errorf("unexpected search results: %+v", decoded)
		}
		raw := encodedKeys(t, decoded)
		if back := raw["results"].([]any)[1].(map[string]any); back["pubDate"] != float64(-1) || back["fileSize"] != float64(0) {
			t.Errorf("encoded unknown result: %v", back)
		}
		// C5: the server keeps any integer a plugin prints (qlonglong): beyond 32 bits, as on 32-bit platforms
		const huge = `{"results":[{"descrLink":"","engineName":"p","fileName":"f","fileSize":1,"fileUrl":"magnet:?","nbLeechers":3000000000,"nbSeeders":5000000000,"pubDate":-1,"siteUrl":""}],"status":"Stopped","total":1}`
		var hugeCounts SearchResults
		if err := json.Unmarshal([]byte(huge), &hugeCounts); err != nil || int64(hugeCounts.Results[0].NumLeeches) != 3000000000 || int64(hugeCounts.Results[0].NumSeeds) != 5000000000 {
			t.Errorf("search result with counts beyond 32 bits: %+v, %v", hugeCounts, err)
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
		tgp := TorrentGenericProperties{AddedOn: time.Unix(1700000000, 0), TimeActive: time.Minute}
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
		seedText := "http://ws.example.com/my%20file/a%2Bb?q=caf%C3%A9" // the non ASCII characters escaped (the server parses it in strict mode)
		reset(`[]`)
		if err = c.AddTorrentWebSeeds(ctx, hash, []*url.URL{seed, seed}); err != nil ||
			serverSecondDecoding(requests[0].Get("urls")) != seedText+"|"+seedText {
			t.Errorf("AddTorrentWebSeeds: err %v, requests %v", err, requests)
		}
		reset(`[]`)
		if err = c.EditTorrentWebSeed(ctx, hash, seed, seed); err != nil || serverSecondDecoding(requests[0].Get("origUrl")) != seedText ||
			serverSecondDecoding(requests[0].Get("newUrl")) != seedText {
			t.Errorf("EditTorrentWebSeed: err %v, requests %v", err, requests)
		}
		if pipeSeed, _ := url.Parse("http://ws.example.com/p?a=1|2"); c.AddTorrentWebSeeds(ctx, hash, []*url.URL{pipeSeed}) == nil {
			t.Error("AddTorrentWebSeeds with a raw |: expected an error")
		}
		// B1 (round 9): the web seeds as written (the server compares QUrl values, where "(" and %28 differ), as
		// AddNewTorrents sends a URL: url.URL.String rewrites the path once it holds a space or a non ASCII character
		for written, want := range map[string]string{
			"http://ws.example.com/Amélie(2001)/":    "http://ws.example.com/Am%C3%A9lie(2001)/",
			"http://ws.example.com/Les Misérables!/": "http://ws.example.com/Les%20Mis%C3%A9rables!/",
			"http://ws.example.com/a b*c/":           "http://ws.example.com/a%20b*c/",
			"http://ws.example.com/x y%2Fz/":         "http://ws.example.com/x%20y%2Fz/",
			"http://ws.example.com/l'été#frag ment!": "http://ws.example.com/l'%C3%A9t%C3%A9#frag%20ment!",
			"http://ws.example.com/q?a=café x&b":     "http://ws.example.com/q?a=caf%C3%A9%20x&b",
		} {
			seed, err := url.Parse(written)
			if err != nil {
				t.Fatalf("parsing %q: %v", written, err)
			}
			for name, call := range map[string]func() (sent []string, err error){
				"AddTorrentWebSeeds": func() ([]string, error) {
					err := c.AddTorrentWebSeeds(ctx, hash, []*url.URL{seed})
					return []string{requests[0].Get("urls")}, err
				},
				"RemoveTorrentWebSeeds": func() ([]string, error) {
					err := c.RemoveTorrentWebSeeds(ctx, hash, []*url.URL{seed})
					return []string{requests[0].Get("urls")}, err
				},
				"EditTorrentWebSeed": func() ([]string, error) {
					err := c.EditTorrentWebSeed(ctx, hash, seed, seed)
					return []string{requests[0].Get("origUrl"), requests[0].Get("newUrl")}, err
				},
			} {
				reset(`[]`)
				sent, err := call()
				if err != nil {
					t.Errorf("%s(%q): %v", name, written, err)
					continue
				}
				for _, value := range sent {
					if got := serverSecondDecoding(value); got != want {
						t.Errorf("%s(%q): the server reads %q, want %q", name, written, got, want)
					}
				}
			}
		}
		// torrent creator and metadata source: the URI invalid characters only ("|" included)
		reset(`[]`)
		if _, err = c.AddTorrentCreatorTask(ctx, TorrentCreatorTaskOptions{SourcePath: "/src", Trackers: [][]string{{special}, {piped}},
			WebSeeds: []string{"http://ws.example.com/café x"}}); err != nil {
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
		if content, err := c.DownloadTorrentContentFileByPath(ctx, hash, "dir/a+b.txt"); err == nil {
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
		// a non nil hash filter without any hash matches no torrent: no request (the server would list every torrent:
		// it splits the list on "|" and skips the empty parts, e.g. the empty InfoHashV2 of a v1 torrent)
		reset(`[]`)
		for _, hashes := range [][]string{{}, {""}, {"", ""}, {"|"}, {"", "||"}} {
			if list, err := c.GetTorrentList(ctx, &TorrentListFilters{Hashes: hashes}); err != nil || list == nil || len(list) != 0 || len(requests) != 0 {
				t.Errorf("GetTorrentList with the hash filter %q: %v, %v, %d requests", hashes, list, err, len(requests))
			}
		}
		if _, err := c.GetTorrentList(ctx, &TorrentListFilters{Hashes: []string{"", "h|"}}); err != nil || len(requests) != 1 {
			t.Errorf("GetTorrentList with a hash among empty ones: %v, %d requests, want 1", err, len(requests))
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
		if version, err := c.GetApplicationVersion(context.Background()); err != nil || version != "5.3.1" {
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
				if strings.Count(printed, redactedValue) != len(secrets) || !strings.Contains(printed, "proxy-user") || !strings.Contains(printed, "/downloads") {
					t.Errorf("%s of %T: %s", format, value, printed)
				}
			}
		}
		// an empty credential is printed as is, the encoding itself is untouched
		if printed := (ApplicationPreferences{WebUIAPIKey: String("")}).String(); strings.Contains(printed, redactedValue) {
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
		// A11: a nil option (e.g. set only in some configurations) is ignored, the others apply
		var unset ClientOption
		if c, err := New(endpoint, NoAuth(), unset, WithUserAgent("my-app/1.0"), nil); err != nil || c.userAgent != "my-app/1.0" {
			t.Errorf("New with nil options: %v", err)
		}
		// A10: an endpoint that does not parse back is refused without printing its query nor its user info
		for _, broken := range []*url.URL{
			{Scheme: "http", Host: "127.0.0.1:8080", RawQuery: "token=s3cret\n"},
			{Scheme: "http", Host: "127.0.0.1:8080 ", User: url.UserPassword("admin", "s3cret"), RawQuery: "token=s3cret"},
		} {
			if c, err := New(broken, NoAuth()); err == nil || c != nil || strings.Contains(err.Error(), "s3cret") {
				t.Errorf("New with an endpoint that does not parse: %v", err)
			}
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
		if len(ti.Files) != 2 || ti.Files[0].Path != "Sintel/Sintel.de.srt" || ti.Files[0].Size.Bytes() != 1652 || ti.Files[1].Index != 1 ||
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
		if meta.Hash != "08ada5a7a6183aae1e09d831df6748d566095a10" || meta.InfoHashV1 != meta.Hash || meta.InfoHashV2 != "" || meta.Info == nil ||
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
		// B N8: an empty web seed is nil, as TorrentWebSeed.URL (not an empty URL)
		var emptySeed TorrentMetadata
		if err := json.Unmarshal([]byte(`{"hash":"h","info":{},"webseeds":["","http://s.example/x"]}`), &emptySeed); err != nil ||
			len(emptySeed.WebSeeds) != 2 || emptySeed.WebSeeds[0] != nil || emptySeed.WebSeeds[1].String() != "http://s.example/x" {
			t.Errorf("empty web seed decoded as %v (%v)", emptySeed.WebSeeds, err)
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
		hybrid := TorrentMetadata{InfoHashV1: "aa", InfoHashV2: "bb", Info: &TorrentMetadataInfo{Name: "a b"}}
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
		if _, err := c.DownloadTorrentContentFile(ctx, "h", -1); err == nil {
			t.Error("negative file index: expected an error")
		}
		if _, err := c.DownloadTorrentContentFileByPath(ctx, "h", "7"); err == nil {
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
		content, err := c.DownloadTorrentContentFile(ctx, "abc", 3)
		if err != nil {
			t.Fatalf("DownloadTorrentContentFile: %v", err)
		}
		data, err := io.ReadAll(content)
		if closeErr := content.Close(); err != nil || closeErr != nil || string(data) != fileContent {
			t.Errorf("streamed content: %q (read err: %v, close err: %v)", data, err, closeErr)
		}
		if content, err = c.DownloadTorrentContentFileByPath(ctx, "abc", "Sintel/Sintel.en.srt"); err != nil {
			t.Fatalf("DownloadTorrentContentFileByPath: %v", err)
		}
		content.Close()
		var httpErr HTTPError
		if _, err = c.downloadTorrentContentFile(ctx, "abc", "missing"); !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusConflict {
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
			if version, err := typed.GetApplicationVersion(context.WithValue(ctx, headerTransport{}, contentType)); err != nil || version != "5.3.1" {
				t.Errorf("text Content-Type %q: %q (%v)", contentType, version, err)
			}
		}
		for _, contentType := range []string{"application/json", "application/json; charset=utf-8", "APPLICATION/JSON; charset=UTF-8"} {
			if info, err := typed.GetBuildInfo(context.WithValue(ctx, headerTransport{}, contentType)); err != nil || info.Qt != "6.9.2" {
				t.Errorf("JSON Content-Type %q: %+v (%v)", contentType, info, err)
			}
		}
		// a Content-Type the server never sends: not an answer of the API, a plain error (not an InternalError); nor
		// does it answer a typed result as text/plain (D2, round 7)
		for _, contentType := range []string{"text/html; charset=utf-8", "", "; charset=utf-8", "application/xml", "text/plain; charset=UTF-8"} {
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
		if !limits.DownloadSpeedLimit.IsUnlimited() || !limits.UploadSpeedLimit.IsUnlimited() || limits.AlternativeDownloadSpeedLimit.Bytes() != 10240 {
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
		if task.WebSeeds != nil || old[0].WebSeeds != nil { // A2 (reviewer B): normalized as the trackers
			t.Errorf("tasks without web seed ([\"\"] on the wire): web seeds %q / %q, want nil", task.WebSeeds, old[0].WebSeeds)
		}
		encoded, _ := json.Marshal(task)
		var sent, got map[string]any
		_ = json.Unmarshal([]byte(payload), &sent)
		_ = json.Unmarshal(encoded, &got)
		delete(sent, "trackers") // [""] (no tracker) decodes to nil, not encoded
		delete(sent, "urlSeeds") // the same for the web seeds
		if !reflect.DeepEqual(sent, got) {
			t.Errorf("5.3 task round trip: %s", encoded)
		}
		// a queued task has no start / finish time: the keys are omitted
		if encoded, _ = json.Marshal(TorrentCreatorTask{ID: "x", Status: TorrentCreatorTaskQueued, TimeAdded: want}); bytes.Contains(encoded, []byte("timeStarted")) {
			t.Errorf("queued task encoded with a start time: %s", encoded)
		}
	})

	t.Run("auth_validation_and_printing", func(t *testing.T) {
		endpoint := &url.URL{Scheme: "http", Host: "127.0.0.1:1", Path: "/qbt", RawQuery: "token=querys3cret"}
		for _, invalid := range []Auth{{}, PasswordAuth("", "secret"), PasswordAuth("admin", ""), BasicAuth("ad:min", "secret"),
			BasicAuth("admin", ""), APIKeyAuth(""), APIKeyAuth("qbt_ key")} {
			if _, err := New(endpoint, invalid); err == nil {
				t.Errorf("New with %v: expected an error", invalid)
			}
		}
		// every fmt verb (not only v, s, q, x: %d or %t used to print the fields by reflection) and the endpoint
		// query: no secret, raw or hex-encoded
		secrets := []string{"pa55word", "s3cretkey", "querys3cret"}
		for _, auth := range []Auth{PasswordAuth("admin", "pa55word"), BasicAuth("admin", "pa55word"), APIKeyAuth("qbt_s3cretkey"), NoAuth()} {
			c, err := New(endpoint, auth)
			if err != nil {
				t.Fatalf("New with %v: %v", auth, err)
			}
			for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "% x", "%d", "%+d", "%t", "%10.3s", "%-v", "%T"} {
				for _, value := range []any{auth, c, []any{auth, c}, struct{ C *Client }{c}} {
					printed := fmt.Sprintf(format, value)
					for _, secret := range secrets {
						if strings.Contains(printed, secret) || strings.Contains(strings.ToLower(printed), hex.EncodeToString([]byte(secret))) {
							t.Errorf("%s of %T reveals %q: %s", format, value, secret, printed)
						}
					}
				}
			}
			if printed := c.String(); printed != "qbtapi.Client{URL: http://127.0.0.1:1/qbt, Auth: "+auth.String()+"}" {
				t.Errorf("Client.String: %s", printed)
			}
		}
		if printed := fmt.Sprintf("%v|%s|%q", PasswordAuth("admin", "pa55word"), BasicAuth("admin", "x"), NoAuth()); printed != `PasswordAuth(user "admin")|BasicAuth(user "admin")|"NoAuth"` {
			t.Errorf("printed auth modes: %s", printed)
		}
	})

	t.Run("endpoint_validation", func(t *testing.T) {
		for _, invalid := range []string{
			"http://admin:secret@127.0.0.1:8080", // user info: sent as Basic credentials by net/http
			"http://admin@127.0.0.1:8080",
			"http://127.0.0.1:8080/api/v2", // the API path is appended by the client
			"http://127.0.0.1:8080/api/v2/",
			"https://example.com/qbt/api/v2//",
			"http://127.0.0.1:8080/api/v2/.", // in any form: a dot segment, upper case, an API method
			"http://127.0.0.1:8080/qbt/API/V2",
			"http://127.0.0.1:8080/api/v2/auth/login",
			"http://127.0.0.1:8080/qbt/api/v2/torrents/info/",
			"ftp://127.0.0.1:8080", // not an http(s) URL
			"127.0.0.1:8080",
			"localhost:8080",
			"http:///path", // no host
		} {
			endpoint, err := url.Parse(invalid)
			if err != nil {
				continue // refused by url.Parse already
			}
			if c, err := New(endpoint, NoAuth()); err == nil || c != nil || strings.Contains(err.Error(), "secret") {
				t.Errorf("New(%q): expected an error without the secret, got %v", invalid, err)
			}
		}
		for _, valid := range []string{"http://127.0.0.1:8080", "https://example.com/qbittorrent/", "http://[::1]:8080/qbt/api/v2x", "http://h/api/v2/qbt?token=x"} {
			endpoint, _ := url.Parse(valid)
			if _, err := New(endpoint, NoAuth()); err != nil {
				t.Errorf("New(%q): %v", valid, err)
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
					writeServerError(w, http.StatusUnauthorized, "") // a rejection of qBittorrent: text/plain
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
				writeServerError(w, http.StatusUnauthorized, "") // a rejection of qBittorrent: text/plain
			case "fails":
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "Fails.")
			case "slow":
				time.Sleep(300 * time.Millisecond)
				writeServerError(w, http.StatusUnauthorized, "") // a rejection of qBittorrent: text/plain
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
		// a rejection is ErrCredentialsRejected on every version, with the 401 HTTPError of qBittorrent ≥ 5.2
		isRejection := func(err error, mode string) bool {
			if !errors.Is(err, ErrCredentialsRejected) {
				return false
			}
			if mode == "401" {
				return isHTTPStatus(err, http.StatusUnauthorized)
			}
			return strings.Contains(err.Error(), "Fails.") && !isHTTPStatus(err, http.StatusUnauthorized)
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
				if err == nil || !strings.Contains(err.Error(), "app/version: auto login failed: ") || !strings.Contains(err.Error(), "auth/login: ") ||
					!isRejection(err, mode) || strings.Count(err.Error(), "executing request failed") != 1 {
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
		if _, err = c.GetApplicationVersion(ctx); err == nil || !strings.Contains(err.Error(), "auto login failed") || isHTTPStatus(err, http.StatusUnauthorized) ||
			errors.Is(err, ErrCredentialsRejected) {
			t.Errorf("login connection closed: %v", err)
		}
		setAnswer("slow")
		timeoutCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		_, err = c.GetApplicationVersion(timeoutCtx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrCredentialsRejected) {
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

		// E3: GetTorrentPeersDelta calls (another torrent) while SyncTorrentPeers polls a torrent (-race): they share
		// the lock of the peers requests, a delta of A is never computed against a response of B
		stateA = TorrentPeers{Hash: hashA}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for round := range 200 {
				session.lock.Lock()
				address, data := peer("198.51.100.1", 8000+round, float64(round))
				session.torrents[hashA] = map[string]map[string]any{address: data} // the previous peer left
				session.lock.Unlock()
				if _, err := c.SyncTorrentPeers(ctx, &stateA); err != nil {
					t.Errorf("SyncTorrentPeers: %v", err)
					return
				}
				checkState(fmt.Sprintf("A while GetTorrentPeersDelta(B) runs, round %d", round), stateA)
			}
		}()
		go func() {
			defer wg.Done()
			for range 200 {
				if _, err := c.GetTorrentPeersDelta(ctx, hashB, 0); err != nil {
					t.Errorf("GetTorrentPeersDelta: %v", err)
					return
				}
			}
		}()
		wg.Wait()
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
		usedJar := func(c *Client) http.CookieJar { return c.client.Jar.(sessionJar).CookieJar } // the jar under the filter of the ended sessions
		if usedJar(third) != jar || usedJar(fourth) != jar || withJar.CheckRedirect != nil {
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
		if version, err := newClient(redirectAll, NoAuth(), followAll).GetApplicationVersion(ctx); err != nil || version != "5.3.1" {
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
		if version, err := c.GetApplicationVersion(ctx); err != nil || version != "5.3.1" || loginCount() != 1 {
			t.Errorf("first request: %q, %v (%d logins)", version, err, loginCount())
		}
		lock.Lock()
		clear(sessions)
		lock.Unlock()
		if version, err := c.GetApplicationVersion(ctx); err != nil || version != "5.3.1" || loginCount() != 2 {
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
		// A3: Logout without a session, its 403 replaced by a web page: the same missing session, a success
		lock.Lock()
		clear(sessions)
		lock.Unlock()
		if err = c.Logout(ctx); err != nil || loginCount() != 3 {
			t.Errorf("Logout without a session behind the proxy: %v (%d logins, want 3)", err, loginCount())
		}
	})

	t.Run("web_page_answers", func(t *testing.T) {
		// an SSO portal (or the WebUI of a wrong path) answering every request with a 200 web page
		var (
			lock        sync.Mutex
			page        = "<html><body>Sign in</body></html>"
			contentType = "text/html; charset=utf-8"
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			body, bodyType := page, contentType
			lock.Unlock()
			w.Header()["Content-Type"] = []string{bodyType} // set even when empty (no sniffing)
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
		content, err := c.DownloadTorrentContentFile(ctx, "0123456789abcdef0123456789abcdef01234567", 0)
		if err != nil {
			t.Fatalf("DownloadTorrentContentFile: %v", err)
		}
		data, err := io.ReadAll(content)
		if closeErr := content.Close(); err != nil || closeErr != nil || string(data) != page {
			t.Errorf("streamed web page: %q (%v, %v)", data, err, closeErr)
		}
		// an XHTML page, and a body without a valid Content-Type (the server always sends one with a body), are
		// refused by the calls without output too
		for _, bodyType := range []string{"application/xhtml+xml", "", "html; charset"} {
			lock.Lock()
			contentType = bodyType
			lock.Unlock()
			if err = c.StopTorrents(ctx, []string{AllTorrents}); err == nil || !strings.Contains(err.Error(), "not a qBittorrent API response") {
				t.Errorf("StopTorrents answered a %q body: %v", bodyType, err)
			}
		}
		// an empty body is not refused by a call without output
		lock.Lock()
		page, contentType = "", "text/html; charset=utf-8"
		lock.Unlock()
		if err = c.StopTorrents(ctx, []string{AllTorrents}); err != nil {
			t.Errorf("StopTorrents (empty web page): %v", err)
		}
		lock.Lock()
		contentType = ""
		lock.Unlock()
		if err = c.StopTorrents(ctx, []string{AllTorrents}); err != nil {
			t.Errorf("StopTorrents (empty body without Content-Type): %v", err)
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
			// a category with a "\n" could never be deleted (removeCategories splits on "\n")
			"CreateCategory (\\n)": func() error { return c.CreateCategory(ctx, "a\nb", nil) },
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
		// a carriage return does not split the list of removeCategories (B2, round 7: such a category can be deleted)
		if err = c.DeleteCategories(ctx, []string{"a\rb"}); err != nil || requests.Load() != 1 {
			t.Errorf("DeleteCategories with a carriage return: %v (%d requests)", err, requests.Load())
		}
		if err = c.CreateCategory(ctx, "a\rb", nil); err != nil || requests.Load() != 2 {
			t.Errorf("CreateCategory with a carriage return: %v (%d requests)", err, requests.Load())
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
			case strings.Contains(r.URL.Path, "/sync/"):
				w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
				_, _ = io.WriteString(w, `{"rid":1,"full_update":true}`)
			case strings.HasSuffix(r.URL.Path, "/app/version"):
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "v5.3.1")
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
		if _, err = c.GetTorrentPeersDelta(ctx, "h", 0); err != nil {
			t.Fatalf("GetTorrentPeersDelta: %v", err)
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
			"GET /qbt/api/v2/sync/torrentPeers?token=a%2Bb&hash=h&rid=0 ",
			"POST /qbt/api/v2/sync/maindata?token=a%2Bb rid=0", // never replayed by the transport (see GetMainDataDelta)
			"POST /qbt/api/v2/torrents/createTags?token=a%2Bb tags=t",
			"POST /qbt/api/v2/torrents/add?token=a%2Bb ",
		}
		lock.Lock()
		defer lock.Unlock()
		if !slices.Equal(requests, want) {
			t.Errorf("requests:\n got %q\nwant %q", requests, want)
		}
	})

	t.Run("versions", func(t *testing.T) {
		for raw, want := range map[string]Version{
			"v5.3.1": "5.3.1", "5.3.1": "5.3.1", " v5.0.0\n": "5.0.0", "2.11.4": "2.11.4", "2.12": "2.12.0", "2": "2.0.0",
			"V5.1.0beta1": "5.1.0beta1", "5.2.4.1": "5.2.4.1", "5.2.4.0": "5.2.4", "05.02.04": "5.2.4", "v5.0.3.10-ee": "5.0.3.10-ee",
			// E6 (round 9): a number after another separator than a dot belongs to the status text
			"5.0-1": "5.0.0-1", "5.1.2_3": "5.1.2_3", "2.11x4": "2.11.0x4",
		} {
			if got, err := ParseVersion(raw); err != nil || got != want {
				t.Errorf("ParseVersion(%q) = %q, %v; want %q", raw, got, err, want)
			}
		}
		for _, invalid := range []string{"", "v", "x5.3", "5.", "5..3", ".5", "5.3.1.2.1", "5.3.x", "5.3be\nta", "99999999999999999999"} {
			if got, err := ParseVersion(invalid); err == nil {
				t.Errorf("ParseVersion(%q) = %q, expected an error", invalid, got)
			}
		}
		// numeric comparison ("2.9" < "2.11", unlike strings), a test release before its release, the invalid
		// versions before every valid one; each group holds equal versions
		groups := [][]Version{{"", "garbage"}, {"2.9"}, {"2.11", "2.11.0"}, {"2.11.2"}, {"5.0.0beta1"}, {"5.0.0rc1"},
			{"5.0.0", "5", "5.0", "v5.0.0"}, {"5.0.0.1"}, {"5.0.1"}, {"5.2"}, {"5.10.0"}}
		for i, group := range groups {
			for j, other := range groups {
				for _, a := range group {
					for _, b := range other {
						if got := a.Compare(b); got != cmp.Compare(i, j) || a.AtLeast(b) != (i >= j) {
							t.Errorf("%q.Compare(%q) = %d, AtLeast %v; want %d", a, b, got, a.AtLeast(b), cmp.Compare(i, j))
						}
					}
				}
			}
		}
		if v := Version("5.3.1"); v.Major() != 5 || v.Minor() != 3 || v.Patch() != 1 || Version("bad").Major() != 0 || Version("5.3.x").Minor() != 0 || Version("2.12").Patch() != 0 {
			t.Errorf("version numbers: %d %d %d", v.Major(), v.Minor(), v.Patch())
		}
		for _, constant := range []Version{MinSupportedQBittorrentVersion, MinSupportedWebAPIVersion, LatestTestedQBittorrentVersion, LatestTestedWebAPIVersion} {
			if canonical, err := ParseVersion(string(constant)); err != nil || canonical != constant {
				t.Errorf("constant %q is not a canonical version: %q (%v)", constant, canonical, err)
			}
		}
		if !LatestTestedQBittorrentVersion.AtLeast(MinSupportedQBittorrentVersion) || !LatestTestedWebAPIVersion.AtLeast(MinSupportedWebAPIVersion) ||
			!Version("v5.2.4").AtLeast("5.2") || Version("5.1.2").AtLeast("5.2") {
			t.Error("version bounds or literals do not compare as expected")
		}
	})

	t.Run("credentials_and_add_sentinels", func(t *testing.T) {
		var (
			lock   sync.Mutex
			answer string // what the fake server answers the logins and the adds
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			mode := answer
			lock.Unlock()
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			switch {
			case strings.HasSuffix(r.URL.Path, "/auth/login") || strings.HasSuffix(r.URL.Path, "/torrents/add"):
				switch mode {
				case "401", "409":
					status, _ := strconv.Atoi(mode)
					w.WriteHeader(status)
				case "fails":
					_, _ = io.WriteString(w, "Fails.")
				default:
					http.SetCookie(w, &http.Cookie{Name: "SID", Value: "s", Path: "/"})
					_, _ = io.WriteString(w, "Ok.")
				}
			case r.Header.Get("Authorization") != "": // Basic credentials refused
				writeServerError(w, http.StatusUnauthorized, "") // a rejection of qBittorrent: text/plain
			case strings.HasSuffix(r.URL.Path, "/torrents/rename"):
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, "Incorrect torrent name")
			default:
				if _, err := r.Cookie("SID"); err != nil { // no session
					w.WriteHeader(http.StatusForbidden)
					_, _ = io.WriteString(w, "Forbidden")
					return
				}
				w.WriteHeader(http.StatusUnauthorized) // e.g. the 401 of the host header validation
			}
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		ctx := context.Background()
		setAnswer := func(mode string) {
			lock.Lock()
			defer lock.Unlock()
			answer = mode
		}
		password, err := New(endpoint, PasswordAuth("admin", "wrong"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		// a rejected login on every version: errors.Is, plus errors.As for the 401 of qBittorrent ≥ 5.2
		setAnswer("401")
		if err = password.Login(ctx); !errors.Is(err, ErrCredentialsRejected) || !isHTTPStatus(err, http.StatusUnauthorized) ||
			!strings.Contains(err.Error(), "auth/login: the server rejected the credentials: 401 Unauthorized") {
			t.Errorf("Login answered 401: %v", err)
		}
		setAnswer("fails")
		if err = password.Login(ctx); !errors.Is(err, ErrCredentialsRejected) || isHTTPStatus(err, http.StatusUnauthorized) ||
			err.Error() != `auth/login: the server rejected the credentials (the server answered "Fails.")` {
			t.Errorf("Login answered Fails.: %v", err)
		}
		// the rejected-login guard returns it too, without a request
		if _, err = password.GetTorrentCount(ctx); !errors.Is(err, ErrCredentialsRejected) || !strings.Contains(err.Error(), "torrents/count: ") {
			t.Errorf("request after the rejected login: %v", err)
		}
		// a 401 that is not a login (e.g. host header validation) is a plain HTTPError
		setAnswer("ok")
		if err = password.Login(ctx); err != nil {
			t.Fatalf("Login: %v", err)
		}
		if _, err = password.GetTorrentCount(ctx); errors.Is(err, ErrCredentialsRejected) || !isHTTPStatus(err, http.StatusUnauthorized) {
			t.Errorf("401 of a request with a session: %v", err)
		}
		// BasicAuth: the 401 of any request
		basic, err := New(endpoint, BasicAuth("admin", "wrong"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if _, err = basic.GetTorrentCount(ctx); !errors.Is(err, ErrCredentialsRejected) || !isHTTPStatus(err, http.StatusUnauthorized) {
			t.Errorf("Basic credentials refused: %v", err)
		}
		// AddNewTorrents adding nothing, on every version
		noAuth, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		magnet, _ := url.Parse("magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567")
		for mode, want := range map[string]string{ // the API method first, as in every request error
			"409":   "torrents/add: no torrent was added: 409 Conflict",
			"fails": `torrents/add: no torrent was added (the server answered "Fails.")`,
		} {
			setAnswer(mode)
			if _, err = noAuth.AddNewTorrents(ctx, nil, []*url.URL{magnet}, nil); !errors.Is(err, ErrTorrentsNotAdded) || isHTTPStatus(err, http.StatusConflict) != (mode == "409") ||
				err.Error() != want {
				t.Errorf("AddNewTorrents answered %s: %v, want %q", mode, err, want)
			}
		}
		setAnswer("ok")
		if _, err = noAuth.AddNewTorrents(ctx, nil, []*url.URL{magnet}, nil); err != nil {
			t.Errorf("AddNewTorrents answered Ok.: %v", err)
		}
		if err = noAuth.RenameTorrent(ctx, "0123456789abcdef0123456789abcdef01234567", "x"); errors.Is(err, ErrTorrentsNotAdded) || !isHTTPStatus(err, http.StatusConflict) ||
			err.Error() != "executing request failed: torrents/rename: 409 Conflict: Incorrect torrent name" {
			t.Errorf("another 409: %v", err)
		}
	})

	t.Run("error_messages", func(t *testing.T) {
		const secret = "QUERYs3cret"
		ctx := context.Background()
		checkError := func(label, method string, err error) {
			t.Helper()
			if err == nil || strings.Contains(err.Error(), secret) || strings.Count(err.Error(), method+": ") != 1 {
				t.Errorf("%s: %v", label, err)
			}
		}
		// a transport error: the URL of the *url.Error without the endpoint query
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		closedAddress := listener.Addr().String()
		_ = listener.Close()
		closed, _ := url.Parse("http://" + closedAddress + "/qbt?token=" + secret)
		c, err := New(closed, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		_, err = c.GetApplicationVersion(ctx)
		var urlErr *url.Error
		if checkError("closed port", "app/version", err); !errors.As(err, &urlErr) || urlErr.URL != "http://"+closedAddress+"/qbt/api/v2/app/version" {
			t.Errorf("closed port: %v", err)
		}
		// a refused redirect: the Location (with the query) is the URL of the *url.Error
		redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://"+r.Host+r.URL.Path+"?"+r.URL.RawQuery, http.StatusMovedPermanently)
		}))
		defer redirect.Close()
		redirected, _ := url.Parse(redirect.URL + "/qbt?token=" + secret)
		if c, err = New(redirected, NoAuth()); err != nil {
			t.Fatalf("New: %v", err)
		}
		_, err = c.GetApplicationVersion(ctx)
		checkError("refused redirect", "app/version", err)
		// a context deadline while waiting for the answer
		slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(200 * time.Millisecond)
		}))
		defer slow.Close()
		slowEndpoint, _ := url.Parse(slow.URL + "/?token=" + secret)
		if c, err = New(slowEndpoint, NoAuth()); err != nil {
			t.Fatalf("New: %v", err)
		}
		deadline, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
		_, err = c.GetApplicationVersion(deadline)
		cancel()
		if checkError("context deadline", "app/version", err); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("context deadline: %v", err)
		}
		// an HTTPError after an automatic login and a replay: the API method named once
		var lock sync.Mutex
		loggedIn := false
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			defer lock.Unlock()
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			switch {
			case strings.HasSuffix(r.URL.Path, "/auth/login"):
				loggedIn = true
				_, _ = io.WriteString(w, "Ok.")
			case !loggedIn:
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, "Forbidden")
			default:
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, "Incorrect torrent name")
			}
		}))
		defer server.Close()
		serverEndpoint, _ := url.Parse(server.URL + "/?token=" + secret)
		if c, err = New(serverEndpoint, PasswordAuth("admin", "pa55")); err != nil {
			t.Fatalf("New: %v", err)
		}
		err = c.RenameTorrent(ctx, "0123456789abcdef0123456789abcdef01234567", "x")
		if checkError("replayed request", "torrents/rename", err); err.Error() != "executing request failed: torrents/rename: 409 Conflict: Incorrect torrent name" {
			t.Errorf("replayed request: %v", err)
		}
	})

	t.Run("preferences_refused_before_sending", func(t *testing.T) {
		var requests atomic.Int64
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		for name, prefs := range map[string]ApplicationPreferences{
			// qBittorrent ≤ 5.1 would read the absent value as 0: every seeding torrent at its limit
			"ratio limit enabled without value":      {MaxRatioEnabled: Bool(true)},
			"seeding limit enabled without value":    {MaxSeedingTimeEnabled: Bool(true), MaxRatio: Float64(2)},
			"inactive limit enabled without value":   {MaxInactiveSeedingTimeEnabled: Bool(true)},
			"username too short":                     {WebUIUsername: String("ab")},
			"username too short in UTF-16 units":     {WebUIUsername: String("\U0001F600")},
			"username with a colon":                  {WebUIUsername: String("ad:min")},
			"password too short":                     {WebUIPassword: String("12345")},
			"password too short in UTF-16 units":     {WebUIPassword: String("\U0001F600\U0001F600a")},
			"ratio limit not encodable (sent alone)": {MaxRatio: Float64(math.NaN())},
		} {
			if err := c.SetApplicationPreferences(ctx, prefs); err == nil {
				t.Errorf("%s: expected an error", name)
			}
		}
		if count := requests.Load(); count != 0 {
			t.Errorf("%d requests sent for refused preferences, want none", count)
		}
		for name, prefs := range map[string]ApplicationPreferences{
			"limits with their values":    {MaxRatioEnabled: Bool(true), MaxRatio: Float64(2), MaxSeedingTimeEnabled: Bool(true), MaxSeedingTime: Int(60)},
			"limits disabled":             {MaxRatioEnabled: Bool(false), MaxSeedingTimeEnabled: Bool(false), MaxInactiveSeedingTimeEnabled: Bool(false)},
			"value alone":                 {MaxInactiveSeedingTime: Int(30)},
			"credentials at their minima": {WebUIUsername: String("a\U0001F600"), WebUIPassword: String("\U0001F600\U0001F600\U0001F600")},
		} {
			before := requests.Load()
			if err := c.SetApplicationPreferences(ctx, prefs); err != nil || requests.Load() != before+1 {
				t.Errorf("%s: %v (%d requests)", name, err, requests.Load()-before)
			}
		}
	})

	t.Run("printing_secrets", func(t *testing.T) {
		const secret = "Pr1vateS3cret"
		values := []any{
			ApplicationPreferences{WebUIPassword: String(secret), ProxyPassword: String(secret), SavePath: String("/downloads")},
			Cookie{Name: "SID", Domain: "example.com", Path: "/", Value: secret, ExpirationDate: time.Unix(1700000000, 0)},
			TorrentSSLParameters{Certificate: "-----BEGIN CERTIFICATE-----", PrivateKey: secret, DHParams: "-----BEGIN DH PARAMETERS-----"},
			// C N2 (round 9): the private key of the torrents an RSS rule adds, alone and in its rule
			RSSTorrentParams{SSLCertificate: String("-----BEGIN CERTIFICATE-----"), SSLPrivateKey: String(secret)},
			&RSSTorrentParams{SSLPrivateKey: String(secret)},
			RSSAutoDownloadingRule{MustContain: "x", TorrentParams: &RSSTorrentParams{SSLPrivateKey: String(secret)}},
		}
		for _, value := range values {
			for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%t", "%8.4s"} {
				for _, printedValue := range []any{value, []any{value}, map[string]any{"k": value}} {
					printed := fmt.Sprintf(format, printedValue)
					if strings.Contains(printed, secret) || strings.Contains(strings.ToLower(printed), hex.EncodeToString([]byte(strings.ToLower(secret)))) ||
						strings.Contains(strings.ToLower(printed), strings.ToLower(hex.EncodeToString([]byte(secret)))) {
						t.Errorf("%s of %T reveals the secret: %s", format, value, printed)
					}
				}
			}
		}
		// A1: fmt cannot call the methods of a value it reaches through an unexported field, nor those of a Client
		// printed by value (a reflect.Value here, as a dereferenced *Client): Auth and Client keep their secrets
		// behind pointers, which fmt prints as addresses there
		queryEndpoint, _ := url.Parse("http://127.0.0.1:8080/?token=" + secret)
		keyClient, err := New(queryEndpoint, APIKeyAuth("qbt_"+secret))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		passwordClient, err := New(queryEndpoint, PasswordAuth("admin", secret))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		type holder struct {
			auth   Auth
			client *Client
		}
		for _, value := range []any{
			holder{auth: PasswordAuth("admin", secret)},
			holder{auth: BasicAuth("admin", secret), client: passwordClient},
			holder{auth: APIKeyAuth(secret), client: keyClient},
			[]holder{{auth: PasswordAuth("admin", secret)}},
			reflect.ValueOf(keyClient).Elem(),
			reflect.ValueOf(passwordClient).Elem(),
		} {
			for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%t", "%8.4s"} {
				printed := fmt.Sprintf(format, value)
				if strings.Contains(printed, secret) || strings.Contains(strings.ToLower(printed), hex.EncodeToString([]byte(strings.ToLower(secret)))) ||
					strings.Contains(strings.ToLower(printed), strings.ToLower(hex.EncodeToString([]byte(secret)))) {
					t.Errorf("%s of a %T reached by reflection reveals the secret: %s", format, value, printed)
				}
			}
		}
		// round 11 (A1): after a failed login, a Client printed by value does not show the cookies the login was sent
		// with (the session ID, the access cookie of a reverse proxy)
		failServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			_, _ = io.WriteString(w, loginFailureResponse)
		}))
		defer failServer.Close()
		failEndpoint, _ := url.Parse(failServer.URL)
		failJar, _ := cookiejar.New(nil)
		failJar.SetCookies(failEndpoint, []*http.Cookie{{Name: "SID", Value: secret + "sid", Path: "/"}, {Name: "pxauth", Value: secret + "proxy", Path: "/"}})
		failClient, err := New(failEndpoint, PasswordAuth("admin", "wrong"), WithHTTPClient(&http.Client{Jar: failJar}))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err = failClient.Login(context.Background()); !errors.Is(err, ErrCredentialsRejected) {
			t.Fatalf("Login: %v, want ErrCredentialsRejected", err)
		}
		for _, format := range []string{"%v", "%+v", "%#v"} {
			if printed := fmt.Sprintf(format, reflect.ValueOf(failClient).Elem()); strings.Contains(printed, secret) {
				t.Errorf("%s of a Client after a failed login reveals the cookies of the login: %s", format, printed)
			}
		}
		if printed := values[1].(Cookie).String(); !strings.Contains(printed, "Value:"+redactedValue) || !strings.Contains(printed, "Domain:example.com") {
			t.Errorf("Cookie.String: %s", printed)
		}
		if printed := fmt.Sprintf("%#v", values[2]); !strings.Contains(printed, `PrivateKey:"[redacted]"`) || !strings.Contains(printed, "BEGIN CERTIFICATE") {
			t.Errorf("TorrentSSLParameters %%#v: %s", printed)
		}
		// empty secrets print as empty, the JSON encodings keep the secrets
		if printed := (Cookie{Name: "a"}).String(); strings.Contains(printed, redactedValue) {
			t.Errorf("empty cookie value: %s", printed)
		}
		if raw := encodedKeys(t, values[1]); raw["value"] != secret {
			t.Errorf("cookie encoding: %v", raw)
		}
		if raw := encodedKeys(t, values[2]); raw["ssl_private_key"] != secret {
			t.Errorf("SSL parameters encoding: %v", raw)
		}
		if printed := fmt.Sprint(values[3]); !strings.Contains(printed, "ssl_private_key:"+redactedValue) || !strings.Contains(printed, "BEGIN CERTIFICATE") {
			t.Errorf("RSSTorrentParams: %s", printed)
		}
		if raw := encodedKeys(t, values[3]); raw["ssl_private_key"] != secret {
			t.Errorf("RSS torrent parameters encoding: %v", raw)
		}
		if printed := fmt.Sprint(RSSTorrentParams{RatioLimit: Float64(math.NaN()), SSLPrivateKey: String(secret)}); !strings.Contains(printed, "unprintable: ") ||
			strings.Contains(printed, secret) {
			t.Errorf("unencodable RSS torrent parameters printed as %s", printed)
		}
		// preferences the JSON encoding refuses print a placeholder instead of panicking
		for _, prefs := range []ApplicationPreferences{{MaxRatio: Float64(math.NaN())}, {MaxRatio: Float64(math.Inf(1))},
			{ScanDirs: &map[string]any{"/watch": make(chan int)}, WebUIPassword: String(secret)}} {
			for _, printed := range []string{prefs.String(), prefs.GoString(), fmt.Sprintf("%d", prefs)} {
				if !strings.Contains(printed, "unprintable: ") || strings.Contains(printed, secret) {
					t.Errorf("unencodable preferences printed as %s", printed)
				}
			}
		}
	})

	t.Run("multipart_file_names", func(t *testing.T) {
		type part struct {
			name, fileName, content string
			header                  textproto.MIMEHeader
		}
		var (
			lock  sync.Mutex
			parts []part
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reader, err := r.MultipartReader()
			if err != nil {
				t.Errorf("multipart reader: %v", err)
				return
			}
			for {
				next, err := reader.NextPart()
				if err != nil {
					break
				}
				content, _ := io.ReadAll(next)
				lock.Lock()
				parts = append(parts, part{name: next.FormName(), fileName: next.FileName(), content: string(content), header: next.Header})
				lock.Unlock()
			}
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			_, _ = io.WriteString(w, "Ok.")
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		// a file name trying to end the part header and inject a header and a part
		name := "a\r\nContent-Disposition: form-data; name=\"x\"; filename=\"evil.torrent\"\r\nX-Injected: 1\r\n\r\nINJECTED.torrent"
		const content = "d4:infod4:name1:aee"
		if _, err = c.AddNewTorrents(context.Background(), map[string][]byte{name: []byte(content)}, nil, nil); err != nil {
			t.Fatalf("AddNewTorrents: %v", err)
		}
		lock.Lock()
		defer lock.Unlock()
		escaped := strings.NewReplacer("\r", "%0D", "\n", "%0A", ";", "%3B").Replace(name)
		if len(parts) != 2 || parts[0].name != "torrents" || parts[0].fileName != escaped || parts[0].content != content ||
			parts[0].header.Get("X-Injected") != "" || parts[1].name != "urls" {
			t.Errorf("parts received: %+v", parts)
		}
	})

	t.Run("add_inputs_checked_before_sending", func(t *testing.T) {
		var requests atomic.Int64
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
			_, _ = io.WriteString(w, `[]`)
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		const v1Hash = "dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c"
		valid, _ := generatedTorrentFile("qbtapi-offline-names")
		// B5 / D-1: the server ignores the file names, B2 / D-3: it refuses a file that is not a torrent with a 415
		// only after adding the URLs (and the files) before it: the files are checked locally instead
		for name, files := range map[string]map[string][]byte{
			"upper case extension": {"Ubuntu.TORRENT": valid},
			"no extension":         {"downloaded": valid},
		} {
			if _, _, err = torrentAddGeneratePayload(files, nil, nil); err != nil {
				t.Errorf("AddNewTorrents payload with a %s: %v", name, err)
			}
		}
		for name, content := range map[string]string{
			"not bencoded":       "this is not a torrent",
			"no info dictionary": "d8:announce3:urle",
			"info not a dict":    "d4:info3:abce",
			"truncated":          string(valid[:len(valid)/2]),
		} {
			files := map[string][]byte{"garbage.torrent": []byte(content)}
			magnet, _ := url.Parse("magnet:?xt=urn:btih:" + v1Hash)
			if _, err = c.AddNewTorrents(ctx, files, []*url.URL{magnet}, nil); err == nil || !strings.Contains(err.Error(), "garbage.torrent") {
				t.Errorf("AddNewTorrents with a file %s: %v, want an error naming it", name, err)
			}
			if _, err = c.ParseTorrentMetadata(ctx, files); err == nil {
				t.Errorf("ParseTorrentMetadata with a file %s: expected an error", name)
			}
		}
		if requests.Load() != 0 {
			t.Errorf("%d requests sent for invalid files, want none", requests.Load())
		}
		// D N2: an error names a refused URL without its query (a tracker passkey, a token)
		const secret = "PASSKEYs3cret"
		hostless, _ := url.Parse("https:///a.torrent?passkey=" + secret)
		controlled := &url.URL{Scheme: "magnet", RawQuery: "xt=urn:btih:" + v1Hash + "&tr=http%3A%2F%2Ft.example%2Fa%3Fk%3D" + secret + "\n"}
		gopher, _ := url.Parse("gopher://example.com/seed?token=" + secret)
		addURL := func(u *url.URL) error { _, err := c.AddNewTorrents(ctx, nil, []*url.URL{u}, nil); return err }
		for name, err := range map[string]error{
			"AddNewTorrents without host":           addURL(hostless),
			"AddNewTorrents with a control":         addURL(controlled),
			"AddTorrentWebSeeds scheme":             c.AddTorrentWebSeeds(ctx, v1Hash, []*url.URL{gopher}),
			"AddTorrentTrackers multi-line tracker": c.AddTorrentTrackers(ctx, []string{v1Hash}, [][]string{{"http://t.example/a?passkey=" + secret + "\nhttp://u.example/a"}}),
		} {
			if err == nil || strings.Contains(err.Error(), secret) {
				t.Errorf("%s: %v", name, err)
			}
		}
		// B3: the xt parameters as libtorrent reads them; N2: no v5 server handles bc://bt/ (read as a local file
		// path); N6: an http(s) URL without a path is downloaded from the root of its host
		for raw, wantErr := range map[string]bool{
			"magnet:?xt.1=urn:btih:" + v1Hash: false,
			"magnet:?XT=urn:btih:" + v1Hash:   false,
			"magnet:?xt.=urn:btih:" + v1Hash:  false,
			"magnet:?dn=no-topic":             true,
			"magnet:?xt.a=urn:btih:" + v1Hash: true,
			"bc://bt/YWJjZA==":                true,
			"https://example.com?id=123":      false,
			"https://example.com":             false,
			"https:///no-host.torrent":        true,
		} {
			parsed, err := url.Parse(raw)
			if err != nil {
				t.Fatalf("parsing %q: %v", raw, err)
			}
			if _, _, err = torrentAddGeneratePayload(nil, []*url.URL{parsed}, nil); (err != nil) != wantErr {
				t.Errorf("AddNewTorrents payload with %s: %v (error expected: %v)", raw, err, wantErr)
			}
		}
	})

	t.Run("values_refused_before_sending", func(t *testing.T) {
		// values the server would silently misread, refused before any request
		var requests atomic.Int64
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			_, _ = io.WriteString(w, "Ok.")
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		const hash = "0123456789abcdef0123456789abcdef01234567"
		// C3: 32 bits ints of the server (QString::toInt fails beyond, the server reads 0 or its default instead);
		// the int of a 32-bit platform cannot go beyond (the values are variables: the conversions are not
		// constant, which would not compile there)
		maxInt32 := int64(math.MaxInt32)
		tooBig, tooSmall := int(maxInt32+1), int(-maxInt32-2)
		int32Cases := map[string]func() error{
			"StopSearch":              func() error { return c.StopSearch(ctx, tooBig) },
			"GetSearchStatus":         func() error { _, err := c.GetSearchStatus(ctx, tooBig); return err },
			"GetSearchResults id":     func() error { _, err := c.GetSearchResults(ctx, tooBig, 0, 0); return err },
			"GetSearchResults limit":  func() error { _, err := c.GetSearchResults(ctx, 1, tooBig, 0); return err },
			"GetSearchResults offset": func() error { _, err := c.GetSearchResults(ctx, 1, 0, tooSmall); return err },
			"DeleteSearch":            func() error { return c.DeleteSearch(ctx, tooBig) },
			"GetLog LastKnownID":      func() error { _, err := c.GetLog(ctx, &LogFilters{LastKnownID: Int(tooBig)}); return err },
			"GetPeerLog LastKnownID":  func() error { _, err := c.GetPeerLog(ctx, &PeerLogFilters{LastKnownID: Int(tooBig)}); return err },
			"GetTorrentList Limit":    func() error { _, err := c.GetTorrentList(ctx, &TorrentListFilters{Limit: Int(tooBig)}); return err },
			"GetTorrentList Offset": func() error {
				_, err := c.GetTorrentList(ctx, &TorrentListFilters{Offset: Int(tooSmall)})
				return err
			},
			"creator PaddedFileSizeLimit": func() error {
				_, err := c.AddTorrentCreatorTask(ctx, TorrentCreatorTaskOptions{SourcePath: "/s", PaddedFileSizeLimit: Int(tooBig)})
				return err
			},
			// C3 (round 8): the RSS rule keys the server reads as 32 bits ints (QJsonValue::toInt: 0 beyond)
			"RSS rule Priority": func() error { return c.SetRSSAutoDownloadingRule(ctx, "r", RSSAutoDownloadingRule{Priority: tooBig}) },
			"RSS rule IgnoreDays": func() error {
				return c.SetRSSAutoDownloadingRule(ctx, "r", RSSAutoDownloadingRule{IgnoreDays: tooSmall})
			},
		}
		if strconv.IntSize == 32 {
			int32Cases = nil
		}
		refused := map[string]func() error{
			"creator PieceSize": func() error {
				_, err := c.AddTorrentCreatorTask(ctx, TorrentCreatorTaskOptions{SourcePath: "/s", PieceSize: Bits(cunits.ImportInBytes(float64(maxInt32 + 1)))})
				return err
			},
			// C1: a wildcard of the server file name filter would delete other plugins
			"UninstallSearchPlugins *": func() error { return c.UninstallSearchPlugins(ctx, []string{"qbtapi_dummy*"}) },
			"UninstallSearchPlugins ?": func() error { return c.UninstallSearchPlugins(ctx, []string{"a", "qbtapi_dumm?"}) },
			"UninstallSearchPlugins [": func() error { return c.UninstallSearchPlugins(ctx, []string{"[q]btapi_dummy"}) },
			// C4: the server stores the names in Latin-1, the values in UTF-8, and sends both back in Latin-1
			"SetCookies value": func() error {
				return c.SetCookies(ctx, []Cookie{{Name: "a", Domain: "example.com", Path: "/", Value: "é€"}})
			},
			"SetCookies name": func() error {
				return c.SetCookies(ctx, []Cookie{{Name: "café", Domain: "example.com", Path: "/", Value: "1"}})
			},
			// C2: the tags and categories of the torrents an RSS rule adds, checked as by AddNewTorrents
			"RSS rule tags": func() error {
				return c.SetRSSAutoDownloadingRule(ctx, "r", RSSAutoDownloadingRule{TorrentParams: &RSSTorrentParams{Tags: []string{"a,b"}}})
			},
			"RSS rule category": func() error {
				return c.SetRSSAutoDownloadingRule(ctx, "r", RSSAutoDownloadingRule{TorrentParams: &RSSTorrentParams{Category: String("a\nb")}})
			},
			"AddNewTorrents category": func() error {
				magnet, _ := url.Parse("magnet:?xt=urn:btih:" + hash)
				_, err := c.AddNewTorrents(ctx, nil, []*url.URL{magnet}, &AddNewTorrentsOptions{Category: String("a\r\nb")})
				return err
			},
			// A1 (reviewer B): an empty tag list removes every tag of the torrents
			"RemoveTorrentTags nil":           func() error { return c.RemoveTorrentTags(ctx, []string{hash}, nil) },
			"RemoveTorrentTags empty":         func() error { return c.RemoveTorrentTags(ctx, []string{hash}, []string{}) },
			"RemoveTorrentTags empty strings": func() error { return c.RemoveTorrentTags(ctx, []string{hash}, []string{"", ""}) },
			// E6: a NaN or infinite ratio limit (the servers store it as is)
			"ShareLimits NaN ratio": func() error {
				return c.SetTorrentShareLimits(ctx, []string{hash}, ShareLimits{RatioLimit: Float64(math.NaN())})
			},
			"AddNewTorrentsOptions infinite ratio": func() error {
				magnet, _ := url.Parse("magnet:?xt=urn:btih:" + hash)
				_, err := c.AddNewTorrents(ctx, nil, []*url.URL{magnet}, &AddNewTorrentsOptions{RatioLimit: Float64(math.Inf(1))})
				return err
			},
			"CategoryOptions -infinite ratio": func() error {
				return c.CreateCategory(ctx, "c", &CategoryOptions{RatioLimit: Float64(math.Inf(-1))})
			},
			// D2: a seeding time limit below a minute would be sent as 0 minutes: reached at once
			"ShareLimits 30s": func() error {
				return c.SetTorrentShareLimits(ctx, []string{hash}, ShareLimits{SeedingTimeLimit: Duration(30 * time.Second)})
			},
			"AddNewTorrentsOptions 59s inactive": func() error {
				magnet, _ := url.Parse("magnet:?xt=urn:btih:" + hash)
				_, err := c.AddNewTorrents(ctx, nil, []*url.URL{magnet}, &AddNewTorrentsOptions{InactiveSeedingTimeLimit: Duration(59 * time.Second)})
				return err
			},
			"CategoryOptions 1ns": func() error {
				return c.EditCategory(ctx, "c", &CategoryOptions{SeedingTimeLimit: Duration(1)})
			},
			"AddNewTorrentsOptions 30s": func() error { // E6 (round 7)
				magnet, _ := url.Parse("magnet:?xt=urn:btih:" + hash)
				_, err := c.AddNewTorrents(ctx, nil, []*url.URL{magnet}, &AddNewTorrentsOptions{SeedingTimeLimit: Duration(30 * time.Second)})
				return err
			},
			// C1 (round 7): the share limits of the torrents an RSS rule adds, checked as by AddNewTorrents
			"RSS rule 30s seeding": func() error {
				return c.SetRSSAutoDownloadingRule(ctx, "r", RSSAutoDownloadingRule{TorrentParams: &RSSTorrentParams{SeedingTimeLimit: Duration(30 * time.Second)}})
			},
			"RSS rule -5min inactive seeding": func() error {
				return c.SetRSSAutoDownloadingRule(ctx, "r", RSSAutoDownloadingRule{TorrentParams: &RSSTorrentParams{InactiveSeedingTimeLimit: Duration(-5 * time.Minute)}})
			},
			"RSS rule negative ratio": func() error {
				return c.SetRSSAutoDownloadingRule(ctx, "r", RSSAutoDownloadingRule{TorrentParams: &RSSTorrentParams{RatioLimit: Float64(-0.5)}})
			},
			// C3 (round 7): a refresh interval overflowing the next refresh time of the server (nanoseconds since 1970)
			"AddRSSFeed refresh interval": func() error {
				return c.AddRSSFeed(ctx, "http://example.com/feed", &AddRSSFeedOptions{RefreshInterval: Duration(math.MaxInt64)})
			},
			"SetRSSFeedRefreshInterval": func() error {
				return c.SetRSSFeedRefreshInterval(ctx, "feed", (math.MaxInt32+1)*time.Second)
			},
			// C4 (round 8): a refresh interval below a second, sent as 0 seconds: the global interval
			"AddRSSFeed refresh interval 500ms": func() error {
				return c.AddRSSFeed(ctx, "http://example.com/feed", &AddRSSFeedOptions{RefreshInterval: Duration(500 * time.Millisecond)})
			},
			"SetRSSFeedRefreshInterval 1ns": func() error { return c.SetRSSFeedRefreshInterval(ctx, "feed", time.Nanosecond) },
			// C2 (round 8): the SSL parameters of an RSS rule, checked as by AddNewTorrents (the server drops them)
			"RSS rule SSL certificate": func() error {
				return c.SetRSSAutoDownloadingRule(ctx, "r", RSSAutoDownloadingRule{TorrentParams: &RSSTorrentParams{SSLCertificate: String("cert")}})
			},
			"RSS rule SSL private key": func() error {
				return c.SetRSSAutoDownloadingRule(ctx, "r", RSSAutoDownloadingRule{TorrentParams: &RSSTorrentParams{SSLPrivateKey: String("key")}})
			},
			"RSS rule SSL DH params": func() error {
				return c.SetRSSAutoDownloadingRule(ctx, "r", RSSAutoDownloadingRule{TorrentParams: &RSSTorrentParams{
					SSLDHParams: String("-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n")}})
			},
			// B3: the category names the server can not store (Session::isValidCategoryName): a backslash, a leading
			// or trailing "/", "//"; silently dropped by torrents/add and the RSS rules, refused by the others
			"CreateCategory leading /": func() error { return c.CreateCategory(ctx, "/a", nil) },
			"EditCategory trailing /":  func() error { return c.EditCategory(ctx, "a/", &CategoryOptions{SavePath: String("/a")}) },
			"SetTorrentCategory //":    func() error { return c.SetTorrentCategory(ctx, []string{hash}, "a//b") },
			"SetTorrentCategory /":     func() error { return c.SetTorrentCategory(ctx, []string{hash}, "/") },
			"CreateCategory backslash": func() error { return c.CreateCategory(ctx, `a\b`, nil) },
			"AddNewTorrents category /x": func() error {
				magnet, _ := url.Parse("magnet:?xt=urn:btih:" + hash)
				_, err := c.AddNewTorrents(ctx, nil, []*url.URL{magnet}, &AddNewTorrentsOptions{Category: String("/x")})
				return err
			},
			"RSS rule category a//b": func() error {
				return c.SetRSSAutoDownloadingRule(ctx, "r", RSSAutoDownloadingRule{TorrentParams: &RSSTorrentParams{Category: String("a//b")}})
			},
			// B N5: an empty tracker URL (a list of them would announce to every tracker and the DHT)
			"ReannounceTorrents empty URL": func() error { return c.ReannounceTorrents(ctx, []string{hash}, []string{""}) },
			// C N2: a LastKnownID below -1 (the server subtracts it in 32 bits: math.MinInt32 overflows, no entry)
			"GetLog LastKnownID -2": func() error { _, err := c.GetLog(ctx, &LogFilters{LastKnownID: Int(-2)}); return err },
			"GetPeerLog LastKnownID -2": func() error {
				_, err := c.GetPeerLog(ctx, &PeerLogFilters{LastKnownID: Int(math.MinInt32)})
				return err
			},
			// E12: the other local checks
			"AddNewTorrents FilePriorities with a file": func() error {
				data, _ := generatedTorrentFile("qbtapi-offline-priorities")
				_, err := c.AddNewTorrents(ctx, map[string][]byte{"a.torrent": data}, nil, &AddNewTorrentsOptions{FilePriorities: []FilePriority{FilePriorityNormal}})
				return err
			},
			"AddNewTorrents no source": func() error { _, err := c.AddNewTorrents(ctx, nil, nil, nil); return err },
			"AddTorrentWebSeeds scheme": func() error {
				seed, _ := url.Parse("gopher://example.com/a")
				return c.AddTorrentWebSeeds(ctx, hash, []*url.URL{seed})
			},
			"EditTorrentTracker tier 256": func() error {
				return c.EditTorrentTracker(ctx, hash, "http://t.example/announce", TorrentTrackerEdit{Tier: Int(256)})
			},
			"EditTorrentTracker tier -1": func() error {
				return c.EditTorrentTracker(ctx, hash, "http://t.example/announce", TorrentTrackerEdit{Tier: Int(-1)})
			},
			"SetTorrentSavePath empty": func() error { return c.SetTorrentSavePath(ctx, []string{hash}, "") },
			"StartSearch empty category": func() error {
				_, err := c.StartSearch(ctx, "pattern", []string{SearchPluginsAll}, "")
				return err
			},
			"DownloadSearchResult no plugin": func() error { return c.DownloadSearchResult(ctx, "http://example.com/a.torrent", "") },
			// B6: the server reads " 1" as the file index 1 (QString::toInt ignores the spaces)
			"DownloadTorrentContentFileByPath": func() error {
				content, err := c.DownloadTorrentContentFileByPath(ctx, hash, " 1")
				if content != nil {
					_ = content.Close()
				}
				return err
			},
		}
		maps.Copy(refused, int32Cases)
		for name, call := range refused {
			if err := call(); err == nil {
				t.Errorf("%s: expected an error", name)
			}
		}
		if requests.Load() != 0 {
			t.Errorf("%d requests sent for refused values, want none", requests.Load())
		}
		// the edges stay accepted
		for name, call := range map[string]func() error{
			"StopSearch MaxInt32":          func() error { return c.StopSearch(ctx, math.MaxInt32) },
			"RemoveTorrentTags some blank": func() error { return c.RemoveTorrentTags(ctx, []string{hash}, []string{"", "a"}) },
			"RemoveTorrentTags blank":      func() error { return c.RemoveTorrentTags(ctx, []string{hash}, []string{"", " "}) }, // a no-op
			"ShareLimits a minute, 0": func() error { // 0: reached at once, a valid choice
				return c.SetTorrentShareLimits(ctx, []string{hash}, ShareLimits{SeedingTimeLimit: Duration(time.Minute), InactiveSeedingTimeLimit: Duration(0)})
			},
			"SetTorrentCategory subcategory":          func() error { return c.SetTorrentCategory(ctx, []string{hash}, "a/b") },
			"CreateCategory carriage return":          func() error { return c.CreateCategory(ctx, "a\rb", nil) },         // B2 (round 7): removeCategories splits on "\n" only
			"CloneRSSAutoDownloadingRule empty names": func() error { return c.CloneRSSAutoDownloadingRule(ctx, "", "") }, // C N2 (round 7): rules named "" exist
			"SetRSSFeedRefreshInterval max": func() error {
				return c.SetRSSFeedRefreshInterval(ctx, "feed", math.MaxInt32*time.Second)
			},
			"SetRSSFeedRefreshInterval 1s": func() error { return c.SetRSSFeedRefreshInterval(ctx, "feed", time.Second) },
			"SetRSSFeedRefreshInterval 0":  func() error { return c.SetRSSFeedRefreshInterval(ctx, "feed", 0) },
			"RSS rule int32 priority, days": func() error {
				return c.SetRSSAutoDownloadingRule(ctx, "r", RSSAutoDownloadingRule{Priority: math.MinInt32, IgnoreDays: math.MaxInt32})
			},
			"RSS rule sentinels": func() error {
				return c.SetRSSAutoDownloadingRule(ctx, "r", RSSAutoDownloadingRule{TorrentParams: &RSSTorrentParams{
					SeedingTimeLimit: Duration(NoSeedingTimeLimit), InactiveSeedingTimeLimit: Duration(GlobalSeedingTimeLimit), RatioLimit: Float64(GlobalRatioLimit),
				}})
			},
			"SetTorrentCategory none":          func() error { return c.SetTorrentCategory(ctx, []string{hash}, "") },
			"GetLog LastKnownID -1":            func() error { _, err := c.GetLog(ctx, &LogFilters{LastKnownID: Int(-1)}); return err },
			"DownloadSearchResult magnet":      func() error { return c.DownloadSearchResult(ctx, "MAGNET:?xt=urn:btih:"+hash, "") },
			"ReannounceTorrents every tracker": func() error { return c.ReannounceTorrents(ctx, []string{hash}, nil) },
			"SetCookies ASCII": func() error {
				return c.SetCookies(ctx, []Cookie{{Name: "a", Domain: "example.com", Path: "/", Value: "1+2/3"}})
			},
			"DownloadTorrentContentFileByPath": func() error { // not a 32 bits int: a path for the server
				content, err := c.DownloadTorrentContentFileByPath(ctx, hash, "99999999999")
				if content != nil {
					_ = content.Close()
				}
				return err
			},
		} {
			if err := call(); err != nil && !strings.Contains(err.Error(), "content type") && !strings.Contains(err.Error(), "Content-Type") {
				t.Errorf("%s: %v", name, err)
			}
		}
	})

	t.Run("search_status_of_another_job", func(t *testing.T) {
		// C3: the server reads an ID it cannot convert as 0 and answers the status of every job: the job returned
		// must be the one asked for
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
			_, _ = io.WriteString(w, `[{"id":7,"status":"Running","total":3}]`)
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if job, err := c.GetSearchStatus(context.Background(), 8); err == nil {
			t.Errorf("GetSearchStatus(8) = %+v when the server answers the job 7: expected an error", job)
		}
		if job, err := c.GetSearchStatus(context.Background(), 7); err != nil || job.ID != 7 {
			t.Errorf("GetSearchStatus(7) = %+v, %v", job, err)
		}
	})

	t.Run("tags_and_trackers_requests", func(t *testing.T) {
		var (
			lock  sync.Mutex
			forms []string
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			lock.Lock()
			forms = append(forms, strings.TrimPrefix(r.URL.Path, "/"+apiPrefix+"/")+" "+r.PostForm.Encode())
			lock.Unlock()
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		if err = c.ClearTorrentTags(ctx, []string{"h1", "h2"}); err != nil {
			t.Fatalf("ClearTorrentTags: %v", err)
		}
		if err = c.RemoveTorrentTags(ctx, []string{"h1"}, []string{"a", "b c"}); err != nil {
			t.Fatalf("RemoveTorrentTags: %v", err)
		}
		// N4: every torrent is "*" for torrents/removeTrackers (qBittorrent 5.1 reads it, not "all")
		if err = c.RemoveTorrentTrackers(ctx, []string{AllTorrents}, []string{"http://t.example/announce"}); err != nil {
			t.Fatalf("RemoveTorrentTrackers: %v", err)
		}
		want := []string{
			"torrents/removeTags hashes=h1%7Ch2&tags=",
			"torrents/removeTags hashes=h1&tags=a%2Cb+c",
			"torrents/removeTrackers hash=%2A&urls=http%3A%2F%2Ft.example%2Fannounce",
		}
		lock.Lock()
		defer lock.Unlock()
		if !slices.Equal(forms, want) {
			t.Errorf("requests:\n got %q\nwant %q", forms, want)
		}
	})

	t.Run("list_parameters_golden", func(t *testing.T) {
		// E9: every list a method sends, with two elements, joined with the separator the server splits it on
		// (qBittorrent 5.3.1 sources: torrentscontroller.cpp `split(u'|')` for the hashes, the peers (:1468), the
		// file indexes (:1044, :1541), the tracker URLs of removeTrackers (:1453) and reannounce (:1903) and the web
		// seeds (:936, :995); `split(u',')` for the tags (:2078, :2099); `split(u'\n')` for the categories of
		// removeCategories and the URLs of add and addTrackers; transfercontroller.cpp:183 for banPeers;
		// searchcontroller.cpp:109, :248, :259, :270 for the plugins)
		var (
			lock     sync.Mutex
			captured []url.Values
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.Header.Get(contentTypeHeader), "multipart/form-data") {
				_ = r.ParseMultipartForm(1 << 20)
			} else {
				_ = r.ParseForm()
			}
			form := url.Values{"method": {strings.TrimPrefix(r.URL.Path, "/"+apiPrefix+"/")}}
			for key, values := range r.Form {
				form[key] = values
			}
			lock.Lock()
			captured = append(captured, form)
			lock.Unlock()
			switch form.Get("method") {
			case "torrents/files":
				w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
				_, _ = io.WriteString(w, "[]")
			case "torrents/downloadLimit", "torrents/uploadLimit", "torrents/addPeers", "clientdata/load":
				w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
				_, _ = io.WriteString(w, "{}")
			default:
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			}
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		const h1, h2 = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
		hashes, joined := []string{h1, h2}, h1+"|"+h2
		seed1, _ := url.Parse("http://s.example/1")
		seed2, _ := url.Parse("http://s.example/2")
		magnet1, _ := url.Parse("magnet:?xt=urn:btih:" + h1)
		magnet2, _ := url.Parse("magnet:?xt=urn:btih:" + h2)
		for _, tc := range []struct {
			name   string
			call   func() error
			method string
			want   url.Values // the list keys (the others not compared)
		}{
			{"DeleteTorrents", func() error { return c.DeleteTorrents(ctx, hashes, false) }, "torrents/delete", url.Values{"hashes": {joined}}},
			{"StopTorrents", func() error { return c.StopTorrents(ctx, hashes) }, "torrents/stop", url.Values{"hashes": {joined}}},
			{"StartTorrents", func() error { return c.StartTorrents(ctx, hashes) }, "torrents/start", url.Values{"hashes": {joined}}},
			{"RecheckTorrents", func() error { return c.RecheckTorrents(ctx, hashes) }, "torrents/recheck", url.Values{"hashes": {joined}}},
			{"ReannounceTorrents", func() error { return c.ReannounceTorrents(ctx, hashes, []string{"http://t/1", "http://t/2"}) }, "torrents/reannounce",
				url.Values{"hashes": {joined}, "urls": {"http://t/1|http://t/2"}}},
			{"IncreaseTorrentPriority", func() error { return c.IncreaseTorrentPriority(ctx, hashes) }, "torrents/increasePrio", url.Values{"hashes": {joined}}},
			{"DecreaseTorrentPriority", func() error { return c.DecreaseTorrentPriority(ctx, hashes) }, "torrents/decreasePrio", url.Values{"hashes": {joined}}},
			{"TopTorrentPriority", func() error { return c.TopTorrentPriority(ctx, hashes) }, "torrents/topPrio", url.Values{"hashes": {joined}}},
			{"BottomTorrentPriority", func() error { return c.BottomTorrentPriority(ctx, hashes) }, "torrents/bottomPrio", url.Values{"hashes": {joined}}},
			{"ToggleTorrentSequentialDownload", func() error { return c.ToggleTorrentSequentialDownload(ctx, hashes) }, "torrents/toggleSequentialDownload",
				url.Values{"hashes": {joined}}},
			{"ToggleTorrentFirstLastPiecePriority", func() error { return c.ToggleTorrentFirstLastPiecePriority(ctx, hashes) }, "torrents/toggleFirstLastPiecePrio",
				url.Values{"hashes": {joined}}},
			{"SetTorrentForceStart", func() error { return c.SetTorrentForceStart(ctx, hashes, true) }, "torrents/setForceStart", url.Values{"hashes": {joined}}},
			{"SetTorrentSuperSeeding", func() error { return c.SetTorrentSuperSeeding(ctx, hashes, true) }, "torrents/setSuperSeeding", url.Values{"hashes": {joined}}},
			{"SetTorrentAutoManagement", func() error { return c.SetTorrentAutoManagement(ctx, hashes, true) }, "torrents/setAutoManagement",
				url.Values{"hashes": {joined}}},
			{"AddTorrentTrackers", func() error {
				return c.AddTorrentTrackers(ctx, hashes, [][]string{{"http://t/1", "http://t/2"}, {"http://t/3"}})
			},
				"torrents/addTrackers", url.Values{"hash": {joined}, "urls": {"http://t/1\nhttp://t/2\n\nhttp://t/3"}}},
			{"RemoveTorrentTrackers", func() error { return c.RemoveTorrentTrackers(ctx, hashes, []string{"http://t/1", "http://t/2"}) }, "torrents/removeTrackers",
				url.Values{"hash": {joined}, "urls": {"http://t/1|http://t/2"}}},
			{"AddTorrentPeers", func() error {
				_, err := c.AddTorrentPeers(ctx, hashes, []string{"192.0.2.1:1", "[2001:db8::1]:2"})
				return err
			},
				"torrents/addPeers", url.Values{"hashes": {joined}, "peers": {"192.0.2.1:1|[2001:db8::1]:2"}}},
			{"GetTorrentDownloadLimits", func() error { _, err := c.GetTorrentDownloadLimits(ctx, hashes); return err }, "torrents/downloadLimit",
				url.Values{"hashes": {joined}}},
			{"SetTorrentDownloadLimit", func() error { return c.SetTorrentDownloadLimit(ctx, hashes, SpeedFromBytes(1024)) }, "torrents/setDownloadLimit",
				url.Values{"hashes": {joined}}},
			{"GetTorrentUploadLimits", func() error { _, err := c.GetTorrentUploadLimits(ctx, hashes); return err }, "torrents/uploadLimit", url.Values{"hashes": {joined}}},
			{"SetTorrentUploadLimit", func() error { return c.SetTorrentUploadLimit(ctx, hashes, SpeedFromBytes(1024)) }, "torrents/setUploadLimit",
				url.Values{"hashes": {joined}}},
			{"SetTorrentShareLimits", func() error { return c.SetTorrentShareLimits(ctx, hashes, ShareLimits{}) }, "torrents/setShareLimits", url.Values{"hashes": {joined}}},
			{"SetTorrentLocation", func() error { return c.SetTorrentLocation(ctx, hashes, "/l") }, "torrents/setLocation", url.Values{"hashes": {joined}}},
			{"SetTorrentCategory", func() error { return c.SetTorrentCategory(ctx, hashes, "c") }, "torrents/setCategory", url.Values{"hashes": {joined}}},
			{"DeleteCategories", func() error { return c.DeleteCategories(ctx, []string{"a", "b c"}) }, "torrents/removeCategories", url.Values{"categories": {"a\nb c"}}},
			{"CreateTags", func() error { return c.CreateTags(ctx, []string{"a", "b c"}) }, "torrents/createTags", url.Values{"tags": {"a,b c"}}},
			{"DeleteTags", func() error { return c.DeleteTags(ctx, []string{"a", "b c"}) }, "torrents/deleteTags", url.Values{"tags": {"a,b c"}}},
			{"AddTorrentTags", func() error { return c.AddTorrentTags(ctx, hashes, []string{"a", "b c"}) }, "torrents/addTags",
				url.Values{"hashes": {joined}, "tags": {"a,b c"}}},
			{"RemoveTorrentTags", func() error { return c.RemoveTorrentTags(ctx, hashes, []string{"a", "b c"}) }, "torrents/removeTags",
				url.Values{"hashes": {joined}, "tags": {"a,b c"}}},
			{"ClearTorrentTags", func() error { return c.ClearTorrentTags(ctx, hashes) }, "torrents/removeTags", url.Values{"hashes": {joined}, "tags": {""}}},
			{"SetTorrentTags", func() error { return c.SetTorrentTags(ctx, hashes, []string{"a", "b c"}) }, "torrents/setTags",
				url.Values{"hashes": {joined}, "tags": {"a,b c"}}},
			{"GetTorrentContents", func() error { _, err := c.GetTorrentContents(ctx, h1, []int{0, 3}); return err }, "torrents/files", url.Values{"indexes": {"0|3"}}},
			{"SetTorrentFilePriority", func() error { return c.SetTorrentFilePriority(ctx, h1, []int{0, 3}, FilePriorityHigh) }, "torrents/filePrio",
				url.Values{"id": {"0|3"}}},
			{"SetTorrentComment", func() error { return c.SetTorrentComment(ctx, hashes, "x") }, "torrents/setComment", url.Values{"hashes": {joined}}},
			{"AddTorrentWebSeeds", func() error { return c.AddTorrentWebSeeds(ctx, h1, []*url.URL{seed1, seed2}) }, "torrents/addWebSeeds",
				url.Values{"urls": {"http://s.example/1|http://s.example/2"}}},
			{"RemoveTorrentWebSeeds", func() error { return c.RemoveTorrentWebSeeds(ctx, h1, []*url.URL{seed1, seed2}) }, "torrents/removeWebSeeds",
				url.Values{"urls": {"http://s.example/1|http://s.example/2"}}},
			{"SetTorrentSavePath", func() error { return c.SetTorrentSavePath(ctx, hashes, "/s") }, "torrents/setSavePath", url.Values{"id": {joined}}},
			{"SetTorrentDownloadPath", func() error { return c.SetTorrentDownloadPath(ctx, hashes, "/d") }, "torrents/setDownloadPath", url.Values{"id": {joined}}},
			{"AddNewTorrents", func() error { _, err := c.AddNewTorrents(ctx, nil, []*url.URL{magnet1, magnet2}, nil); return err }, "torrents/add",
				url.Values{"urls": {magnet1.String() + "\n" + magnet2.String()}}},
			{"BanPeers", func() error { return c.BanPeers(ctx, []string{"192.0.2.1:1", "192.0.2.2:2"}) }, "transfer/banPeers",
				url.Values{"peers": {"192.0.2.1:1|192.0.2.2:2"}}},
			{"InstallSearchPlugins", func() error { return c.InstallSearchPlugins(ctx, []string{"http://p.example/a.py", "/p/b.py"}) }, "search/installPlugin",
				url.Values{"sources": {"http://p.example/a.py|/p/b.py"}}},
			{"UninstallSearchPlugins", func() error { return c.UninstallSearchPlugins(ctx, []string{"a", "b"}) }, "search/uninstallPlugin", url.Values{"names": {"a|b"}}},
			{"SetSearchPluginsEnabled", func() error { return c.SetSearchPluginsEnabled(ctx, []string{"a", "b"}, true) }, "search/enablePlugin", url.Values{"names": {"a|b"}}},
			{"LoadClientData", func() error { _, err := c.LoadClientData(ctx, []string{"a", "b"}); return err }, "clientdata/load", url.Values{"keys": {`["a","b"]`}}},
		} {
			lock.Lock()
			captured = nil
			lock.Unlock()
			if err := tc.call(); err != nil {
				t.Errorf("%s: %v", tc.name, err)
				continue
			}
			lock.Lock()
			requests := captured
			lock.Unlock()
			if len(requests) != 1 || requests[0].Get("method") != tc.method {
				t.Errorf("%s: requests %v, want one %s", tc.name, requests, tc.method)
				continue
			}
			for key, want := range tc.want {
				if got := requests[0][key]; !slices.Equal(got, want) {
					t.Errorf("%s: %s = %q, want %q", tc.name, key, got, want)
				}
			}
			// B3 (round 9): a hash that is empty or holds "|" is refused before any request: torrents/setTags (:2077)
			// and torrents/removeTrackers (:1452) skip the empty parts of the list ({AllTorrents, ""} is every torrent
			// there), the other actions read them as no torrent
			if !slices.ContainsFunc([]string{"hashes", "hash", "id"}, func(key string) bool { return slices.Equal(tc.want[key], []string{joined}) }) {
				continue
			}
			for _, invalid := range [][]string{{AllTorrents, ""}, {"", h1}, {h1 + "|" + h2}, {""}} {
				lock.Lock()
				captured = nil
				lock.Unlock()
				hashes = invalid
				err := tc.call()
				hashes = []string{h1, h2}
				lock.Lock()
				sent := len(captured)
				lock.Unlock()
				if err == nil || sent != 0 {
					t.Errorf("%s(%q): %v, %d requests (want an error, none)", tc.name, invalid, err, sent)
				}
			}
		}
		// StartSearch: the plugins of a search
		lock.Lock()
		captured = nil
		lock.Unlock()
		_, _ = c.StartSearch(ctx, "p", []string{"a", "b"}, SearchCategoryAll) // the answer is no job: only the form counts
		lock.Lock()
		defer lock.Unlock()
		if len(captured) != 1 || captured[0].Get("plugins") != "a|b" {
			t.Errorf("StartSearch: requests %v, want plugins a|b", captured)
		}
	})

	t.Run("multipart_file_names_as_the_server_reads_them", func(t *testing.T) {
		// B1: the server splits the Content-Disposition header line on ";" and keys the files by the file name it
		// reads (requestparser.cpp parseFormData, webapplication.cpp DataMap): names differing after a ";" (or
		// only by an escape) must reach it distinct
		var (
			lock  sync.Mutex
			names = map[string]int{}
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			lock.Lock()
			for _, line := range strings.Split(string(body), "\r\n") {
				if !strings.HasPrefix(line, "Content-Disposition:") {
					continue
				}
				for _, directive := range strings.Split(line, ";") { // the parsing of the server
					key, value, found := strings.Cut(directive, "=")
					if value = strings.TrimSpace(value); found && strings.ToLower(strings.TrimSpace(key)) == "filename" {
						if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
							value = value[1 : len(value)-1]
						}
						names[value]++
					}
				}
			}
			lock.Unlock()
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			_, _ = io.WriteString(w, "Ok.")
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		const content = "d4:infod4:name1:aee"
		files := map[string][]byte{}
		for _, name := range []string{"show; part 1.torrent", "show; part 2.torrent", "a;b", "a%3Bb", "a\nb", "a%0Ab", "50%.torrent", "x"} {
			files[name] = []byte(content)
		}
		if _, err = c.AddNewTorrents(context.Background(), files, nil, nil); err != nil {
			t.Fatalf("AddNewTorrents: %v", err)
		}
		lock.Lock()
		defer lock.Unlock()
		if len(names) != len(files) {
			t.Errorf("the server reads %d distinct file names for %d files: %q", len(names), len(files), names)
		}
	})

	t.Run("separators_and_controls_in_values", func(t *testing.T) {
		var (
			lock  sync.Mutex
			forms []url.Values
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			lock.Lock()
			forms = append(forms, r.PostForm)
			lock.Unlock()
			w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
			_, _ = io.WriteString(w, `{"id":1}`)
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		for name, call := range map[string]func() error{
			// the server splits the lists on "|": a plugin name never contains it, a path can not be escaped
			"StartSearch":            func() error { _, err := c.StartSearch(ctx, "x", []string{"a|b"}, SearchCategoryAll); return err },
			"UninstallSearchPlugins": func() error { return c.UninstallSearchPlugins(ctx, []string{"a", "b|c"}) },
			"SetSearchPluginsEnabled": func() error {
				return c.SetSearchPluginsEnabled(ctx, []string{"a|b"}, true)
			},
			"InstallSearchPlugins (path)": func() error { return c.InstallSearchPlugins(ctx, []string{"/plugins/a|b.py"}) },
			// round 11 (C5): the server splits the peers on "|" and bans each part
			"BanPeers": func() error { return c.BanPeers(ctx, []string{"192.0.2.1:1|192.0.2.2:2"}) },
			// a line break splits the URL list of torrents/add: a hand-built URL can carry one in its query
			"AddNewTorrents (line break)": func() error {
				_, err := c.AddNewTorrents(ctx, nil, []*url.URL{{Scheme: "magnet", RawQuery: "xt=urn:btih:0123456789abcdef0123456789abcdef01234567\nhttp://127.0.0.1:1/injected.torrent"}}, nil)
				return err
			},
			"AddNewTorrents (control character)": func() error {
				_, err := c.AddNewTorrents(ctx, nil, []*url.URL{{Scheme: "magnet", RawQuery: "xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=a\x7fb"}}, nil)
				return err
			},
		} {
			if err := call(); err == nil {
				t.Errorf("%s: expected an error", name)
			}
		}
		lock.Lock()
		if len(forms) != 0 {
			t.Errorf("%d requests sent with refused values: %v", len(forms), forms)
		}
		lock.Unlock()
		// a "|" in a plugin URL is percent-encoded (the same URL for the server)
		if err = c.InstallSearchPlugins(ctx, []string{"https://example.com/a|b.py", "FILE:///plugins/x|y.py", "/plugins/z.py"}); err != nil {
			t.Fatalf("InstallSearchPlugins: %v", err)
		}
		if _, err = c.StartSearch(ctx, "x", []string{"a", "b"}, SearchCategoryAll); err != nil {
			t.Fatalf("StartSearch: %v", err)
		}
		lock.Lock()
		defer lock.Unlock()
		if len(forms) != 2 || forms[0].Get("sources") != "https://example.com/a%7Cb.py|FILE:///plugins/x%7Cy.py|/plugins/z.py" || forms[1].Get("plugins") != "a|b" {
			t.Errorf("forms sent: %v", forms)
		}
	})

	t.Run("login_without_session_cookie", func(t *testing.T) {
		// the server accepts the login of a valid session without checking the credentials (every v5
		// version): the client sends its logins without the session cookie. A successful Login ends the session
		// it replaced (auth/logout with the old cookie only), and a rejection (401) is confirmed by a request
		// without session (the 403 of a missing session)
		var (
			lock         sync.Mutex
			password     = "old-pa55"
			sessions     = map[string]bool{}
			opened       int
			loginCookies []string
			seenCookies  []string // other requests: "<scope/action> <Cookie header>"
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			defer lock.Unlock()
			cookie, cookieErr := r.Cookie("SID")
			validSession := cookieErr == nil && sessions[cookie.Value]
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			if strings.HasSuffix(r.URL.Path, "/auth/login") {
				loginCookies = append(loginCookies, r.Header.Get("Cookie"))
				switch {
				case validSession:
					_, _ = io.WriteString(w, "Ok.")
				case r.PostFormValue("password") == password:
					opened++
					sid := fmt.Sprintf("sid%d", opened)
					sessions[sid] = true
					http.SetCookie(w, &http.Cookie{Name: "SID", Value: sid, Path: "/"})
					_, _ = io.WriteString(w, "Ok.")
				default:
					writeServerError(w, http.StatusUnauthorized, "") // a rejection of qBittorrent: text/plain
				}
				return
			}
			seenCookies = append(seenCookies, strings.TrimPrefix(r.URL.Path, "/api/v2/")+" "+r.Header.Get("Cookie"))
			if !validSession {
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, "Forbidden")
				return
			}
			if strings.HasSuffix(r.URL.Path, "/auth/logout") {
				delete(sessions, cookie.Value)
				http.SetCookie(w, &http.Cookie{Name: "SID", Path: "/", MaxAge: -1}) // as the server: the cookie expires
				return
			}
			_, _ = io.WriteString(w, "v5.3.1")
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, PasswordAuth("admin", "old-pa55"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		if err = c.Login(ctx); err != nil {
			t.Fatalf("Login: %v", err)
		}
		if _, err = c.GetApplicationVersion(ctx); err != nil {
			t.Fatalf("GetApplicationVersion: %v", err)
		}
		// the password changes on the server, the session stays valid: Login checks the credentials anyway
		lock.Lock()
		password = "new-pa55"
		lock.Unlock()
		if err = c.Login(ctx); !errors.Is(err, ErrCredentialsRejected) {
			t.Errorf("Login with a valid session and a changed password: %v", err)
		}
		if _, err = c.GetApplicationVersion(ctx); err != nil {
			t.Errorf("request on the still valid session: %v", err)
		}
		// the password is back: the new session replaces the old one in the jar, the old one is ended on the server
		// (the answer of its logout, expiring the session cookie, is not stored: the jar keeps the new session)
		lock.Lock()
		password = "old-pa55"
		lock.Unlock()
		if err = c.Login(ctx); err != nil {
			t.Fatalf("Login: %v", err)
		}
		if _, err = c.GetApplicationVersion(ctx); err != nil {
			t.Fatalf("GetApplicationVersion: %v", err)
		}
		lock.Lock()
		defer lock.Unlock()
		wantSeen := []string{"app/version SID=sid1", "app/webapiVersion ", "app/version SID=sid1", "auth/logout SID=sid1", "app/version SID=sid2"}
		if !slices.Equal(loginCookies, []string{"", "", ""}) || !slices.Equal(seenCookies, wantSeen) {
			t.Errorf("cookies sent: logins %q, other requests %q, want %q", loginCookies, seenCookies, wantSeen)
		}
		if !maps.Equal(sessions, map[string]bool{"sid2": true}) {
			t.Errorf("sessions left on the server: %v, want only the one of the last Login", sessions)
		}
		if c.loginClient.Jar != nil || c.client.Jar == nil || c.loginClient.Transport != c.client.Transport {
			t.Error("the login client must be the client without its jar")
		}
	})

	t.Run("login_keeps_other_cookies", func(t *testing.T) {
		// A4: a reverse proxy requiring its own access cookie (set by the caller in the jar) on every request, and
		// setting it again in every answer, the login answers included (E2), in front of a server naming its
		// session cookie otherwise than "SID" (the WebAPI\SessionCookieName setting of qBittorrent ≤ 5.1): the
		// logins carry the jar cookies but the session ones. Every value is shaped like a session ID (32 base64
		// characters): only a cookie a successful login created (not held before) is learnt as a session cookie
		sessionID := func(seed string) string {
			return base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("%24s", seed)))
		}
		proxyAccess := sessionID("proxy-access")
		var (
			lock         sync.Mutex
			sessions     = map[string]bool{}
			opened       int
			ended        []string
			loginCookies []string
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			defer lock.Unlock()
			if access, err := r.Cookie("proxy_access"); err != nil || access.Value != proxyAccess {
				w.Header().Set(contentTypeHeader, "text/html")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, "<html><body>Sign in to the proxy</body></html>")
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "proxy_access", Value: proxyAccess, Path: "/"}) // refreshed
			cookie, cookieErr := r.Cookie("MYSID")
			validSession := cookieErr == nil && sessions[cookie.Value]
			if strings.HasSuffix(r.URL.Path, "/auth/login") {
				var names []string
				for _, sent := range r.Cookies() {
					names = append(names, sent.Name)
				}
				slices.Sort(names)
				loginCookies = append(loginCookies, strings.Join(names, ","))
				if !validSession { // a valid session is accepted without checking the credentials
					opened++
					sid := sessionID(fmt.Sprintf("sid%d", opened))
					sessions[sid] = true
					http.SetCookie(w, &http.Cookie{Name: "MYSID", Value: sid, Path: "/"})
				}
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "Ok.")
				return
			}
			if !validSession {
				writeServerError(w, http.StatusForbidden, "")
				return
			}
			if strings.HasSuffix(r.URL.Path, "/auth/logout") {
				delete(sessions, cookie.Value)
				ended = append(ended, cookie.Value)
				return
			}
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			_, _ = io.WriteString(w, "v5.1.2")
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		jar, _ := cookiejar.New(nil)
		jar.SetCookies(endpoint, []*http.Cookie{
			{Name: "proxy_access", Value: proxyAccess, Path: "/"},
			{Name: "SID", Value: "stale", Path: "/"},          // default session cookie names, left out of the logins
			{Name: "QBT_SID_8080", Value: "stale", Path: "/"}, // (qBittorrent ≤ 5.1, ≥ 5.2)
		})
		c, err := New(endpoint, PasswordAuth("admin", "pa55"), WithHTTPClient(&http.Client{Jar: jar}))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		if _, err = c.GetApplicationVersion(ctx); err != nil { // automatic login
			t.Fatalf("GetApplicationVersion through the proxy: %v", err)
		}
		for range 2 { // MYSID was created by the first login: a session cookie; proxy_access was held: it is not
			if err = c.Login(ctx); err != nil {
				t.Fatalf("Login through the proxy: %v", err)
			}
			if _, err = c.GetApplicationVersion(ctx); err != nil {
				t.Fatalf("GetApplicationVersion: %v", err)
			}
		}
		lock.Lock()
		defer lock.Unlock()
		if want := []string{"proxy_access", "proxy_access", "proxy_access"}; !slices.Equal(loginCookies, want) {
			t.Errorf("cookies of the logins: %q, want %q", loginCookies, want)
		}
		// each Login checked the credentials (a new session), and ended the session it replaced
		if wantEnded := []string{sessionID("sid1"), sessionID("sid2")}; opened != 3 || len(sessions) != 1 || !slices.Equal(ended, wantEnded) {
			t.Errorf("%d sessions opened (want 3), %d left (want 1), ended %q (want %q)", opened, len(sessions), ended, wantEnded)
		}
	})

	t.Run("proxy_unauthorized_not_a_rejection", func(t *testing.T) {
		// A5: a 401 that does not come from qBittorrent (not text/plain: the page of a reverse proxy) is not a
		// rejection of the credentials, and does not stop the automatic logins
		var (
			lock    sync.Mutex
			logins  int
			proxyOn = true
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			defer lock.Unlock()
			if proxyOn {
				w.Header().Set(contentTypeHeader, "text/html; charset=utf-8")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, "<html><body>401 Authorization Required</body></html>")
				return
			}
			if strings.HasSuffix(r.URL.Path, "/auth/login") {
				logins++
				http.SetCookie(w, &http.Cookie{Name: "SID", Value: "s", Path: "/"})
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "Ok.")
				return
			}
			if _, err := r.Cookie("SID"); err != nil {
				writeServerError(w, http.StatusForbidden, "")
				return
			}
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			_, _ = io.WriteString(w, "v5.3.1")
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		ctx := context.Background()
		password, err := New(endpoint, PasswordAuth("admin", "pa55"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		basic, err := New(endpoint, BasicAuth("admin", "pa55"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		for name, call := range map[string]func() error{
			"Login":             func() error { return password.Login(ctx) },
			"automatic login":   func() error { _, err := password.GetApplicationVersion(ctx); return err },
			"basic credentials": func() error { _, err := basic.GetApplicationVersion(ctx); return err },
		} {
			if err := call(); errors.Is(err, ErrCredentialsRejected) || !isHTTPStatus(err, http.StatusUnauthorized) {
				t.Errorf("%s answered by the 401 page of a proxy: %v, want a plain 401 HTTPError", name, err)
			}
		}
		// the proxy lets the requests through: the next request logs in (no rejection was recorded)
		lock.Lock()
		proxyOn = false
		lock.Unlock()
		if version, err := password.GetApplicationVersion(ctx); err != nil || version != "5.3.1" {
			t.Errorf("request once the proxy lets it through: %q, %v", version, err)
		}
		lock.Lock()
		defer lock.Unlock()
		if logins != 1 {
			t.Errorf("%d logins reached the server, want 1", logins)
		}
	})

	t.Run("credentials_rejection_confirmed", func(t *testing.T) {
		// A2: a text/plain 401 to credentials is only a rejection once a request without credentials nor session
		// cookie gets the 403 of a missing session. qBittorrent answers the same 401 to a request failing its Host
		// header validation or its CSRF protection, and a reverse proxy written in Go (http.Error) a text/plain
		// 401 too: the client then keeps logging in (no rejection recorded)
		var (
			lock   sync.Mutex
			mode   string // "hostcheck", "goproxy", "reject" (qBittorrent ≥ 5.2 refusing the credentials) or "" (accept)
			logins int
			probes []string // the confirmation requests: "<path> <Cookie> <Authorization>"
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			defer lock.Unlock()
			isLogin := strings.HasSuffix(r.URL.Path, "/auth/login")
			if isLogin {
				logins++
			} else if strings.HasSuffix(r.URL.Path, "/app/webapiVersion") {
				probes = append(probes, r.URL.Path+" "+r.Header.Get("Cookie")+" "+r.Header.Get(authorizationHeader))
			}
			switch mode {
			case "hostcheck": // every request, before the session and the credentials are looked at
				writeServerError(w, http.StatusUnauthorized, "")
			case "goproxy": // the proxy refuses every request without its cookie
				if access, err := r.Cookie("proxy_access"); err != nil || access.Value != "granted" {
					http.Error(w, "Unauthorized", http.StatusUnauthorized)
					return
				}
				fallthrough
			default:
				_, password, basic := r.BasicAuth()
				switch {
				case isLogin && r.PostFormValue("password") != "pa55", basic && password != "pa55":
					writeServerError(w, http.StatusUnauthorized, "") // the credentials refused
				case isLogin:
					http.SetCookie(w, &http.Cookie{Name: "SID", Value: "s", Path: "/"})
					w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
					_, _ = io.WriteString(w, "Ok.")
				case basic:
					w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
					_, _ = io.WriteString(w, "v5.3.1")
				default:
					if _, err := r.Cookie("SID"); err != nil {
						writeServerError(w, http.StatusForbidden, "") // the 403 of a missing session
						return
					}
					w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
					_, _ = io.WriteString(w, "v5.3.1")
				}
			}
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		ctx := context.Background()
		set := func(newMode string) (loginsBefore int) {
			lock.Lock()
			defer lock.Unlock()
			mode, probes = newMode, nil
			return logins
		}
		loginsSince := func(before int) int {
			lock.Lock()
			defer lock.Unlock()
			return logins - before
		}
		for _, current := range []string{"hostcheck", "goproxy"} {
			before := set(current)
			jar, _ := cookiejar.New(nil)
			password, err := New(endpoint, PasswordAuth("admin", "pa55"), WithHTTPClient(&http.Client{Jar: jar}))
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			basic, err := New(endpoint, BasicAuth("admin", "pa55"), WithHTTPClient(&http.Client{Jar: jar}))
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			for name, call := range map[string]func() error{
				"Login":             func() error { return password.Login(ctx) },
				"basic credentials": func() error { _, err := basic.GetApplicationVersion(ctx); return err },
			} {
				if err := call(); errors.Is(err, ErrCredentialsRejected) || !isHTTPStatus(err, http.StatusUnauthorized) {
					t.Errorf("%s: %s: %v, want a plain 401 HTTPError", current, name, err)
				}
			}
			lock.Lock()
			if len(probes) != 2 {
				t.Errorf("%s: %d confirmation requests, want 2 (Login, basic credentials)", current, len(probes))
			}
			lock.Unlock()
			// no rejection was recorded: once the cause of the 401 is gone (the Host header validation fixed, the
			// cookie of the proxy in the jar), the automatic login goes through
			if current == "goproxy" {
				jar.SetCookies(endpoint, []*http.Cookie{{Name: "proxy_access", Value: "granted", Path: "/"}})
			} else {
				set("")
			}
			if _, err = password.GetApplicationVersion(ctx); err != nil || password.loginRejection != nil {
				t.Errorf("%s: request once the 401 is gone: %v (rejection %v)", current, err, password.loginRejection)
			}
			if sent := loginsSince(before); sent != 2 {
				t.Errorf("%s: %d logins, want 2 (Login, then the automatic login)", current, sent)
			}
		}
		// the server refused the credentials: the request without them gets the 403 of a missing session
		before := set("reject")
		password, err := New(endpoint, PasswordAuth("admin", "wrong"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		basic, err := New(endpoint, BasicAuth("admin", "wrong"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		for _, step := range []struct { // in order: the explicit Login first, its rejection stops the automatic login
			name string
			call func() error
		}{
			{"Login", func() error { return password.Login(ctx) }},
			{"automatic login", func() error { _, err := password.GetApplicationVersion(ctx); return err }},
			{"basic credentials", func() error { _, err := basic.GetApplicationVersion(ctx); return err }},
		} {
			if err := step.call(); !errors.Is(err, ErrCredentialsRejected) || !isHTTPStatus(err, http.StatusUnauthorized) {
				t.Errorf("reject: %s: %v, want ErrCredentialsRejected wrapping the 401 HTTPError", step.name, err)
			}
		}
		if sent := loginsSince(before); sent != 1 || password.loginRejection == nil {
			t.Errorf("reject: %d logins (want 1: the rejection stops the automatic logins), rejection %v", sent, password.loginRejection)
		}
		lock.Lock()
		defer lock.Unlock()
		// the confirmation requests: app/webapiVersion, without credentials nor session cookie (Login, basic)
		if want := []string{"/api/v2/app/webapiVersion  ", "/api/v2/app/webapiVersion  "}; !slices.Equal(probes, want) {
			t.Errorf("confirmation requests %q, want %q", probes, want)
		}
	})

	t.Run("basic_credentials_rejection_guard", func(t *testing.T) {
		// D2 (round 8): once the server rejected the Basic credentials, BasicAuth sends them no more until a Login
		// succeeds (each failed attempt counts towards the server ban of the client IP): concurrent requests of a
		// client without session send them once, and so do the requests after a session ended
		var (
			lock     sync.Mutex
			password = "pa55"
			failures int // requests carrying refused credentials (Basic or login form)
			sessions = map[string]bool{}
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			defer lock.Unlock()
			if cookie, err := r.Cookie("SID"); err == nil && sessions[cookie.Value] && !strings.HasSuffix(r.URL.Path, "/auth/login") {
				if strings.HasSuffix(r.URL.Path, "/auth/logout") {
					delete(sessions, cookie.Value)
					return
				}
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "v5.3.1")
				return
			}
			_, basicPassword, basic := r.BasicAuth()
			switch {
			case strings.HasSuffix(r.URL.Path, "/auth/login") && r.PostFormValue("password") != password, basic && basicPassword != password:
				failures++
				writeServerError(w, http.StatusUnauthorized, "")
			case basic:
				sid := base64.StdEncoding.EncodeToString(fmt.Appendf(nil, "session %16d", len(sessions)))
				sessions[sid] = true
				http.SetCookie(w, &http.Cookie{Name: "SID", Value: sid, Path: "/"})
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				if strings.HasSuffix(r.URL.Path, "/auth/login") {
					_, _ = io.WriteString(w, "Ok.")
				} else {
					_, _ = io.WriteString(w, "v5.3.1")
				}
			default:
				writeServerError(w, http.StatusForbidden, "") // the 403 of a missing session
			}
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		// a misuse of loginLock (a wait that never ends) fails the calls here, not the whole run at its timeout
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		failuresSince := func(before int) int {
			lock.Lock()
			defer lock.Unlock()
			return failures - before
		}
		concurrently := func(client *Client) (errs []error) {
			var (
				wait    sync.WaitGroup
				errLock sync.Mutex
			)
			for range 16 {
				wait.Add(1)
				go func() {
					defer wait.Done()
					_, err := client.GetApplicationVersion(ctx)
					errLock.Lock()
					errs = append(errs, err)
					errLock.Unlock()
				}()
			}
			wait.Wait()
			return
		}
		c, err := New(endpoint, BasicAuth("admin", "wrong"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		// a client without session: one request sends the credentials, the others get its rejection
		for _, err := range concurrently(c) {
			if !errors.Is(err, ErrCredentialsRejected) || !isHTTPStatus(err, http.StatusUnauthorized) {
				t.Errorf("concurrent requests with rejected credentials: %v, want ErrCredentialsRejected wrapping the 401", err)
			}
		}
		if sent := failuresSince(0); sent != 1 {
			t.Errorf("%d requests with the rejected credentials, want 1", sent)
		}
		// Logout is not sent either; Login is, and its success resumes the requests
		if err = c.Logout(ctx); !errors.Is(err, ErrCredentialsRejected) || failuresSince(0) != 1 {
			t.Errorf("Logout after the rejection: %v, %d failed attempts (want ErrCredentialsRejected, 1)", err, failuresSince(0))
		}
		if err = c.Login(ctx); !errors.Is(err, ErrCredentialsRejected) || failuresSince(0) != 2 {
			t.Errorf("Login with the rejected credentials: %v, %d failed attempts (want ErrCredentialsRejected, 2)", err, failuresSince(0))
		}
		lock.Lock()
		password = "wrong" // the WebUI password changed to the one of the client
		lock.Unlock()
		if err = c.Login(ctx); err != nil {
			t.Fatalf("Login with the accepted credentials: %v", err)
		}
		for _, err := range concurrently(c) {
			if err != nil {
				t.Errorf("requests after a successful Login: %v", err)
			}
		}
		// the session ends and the password changes: the requests sent then are refused (each one in flight sent
		// the credentials, at most), the later ones are not sent
		lock.Lock()
		password, sessions = "changed", map[string]bool{}
		lock.Unlock()
		if _, err = c.GetApplicationVersion(ctx); !errors.Is(err, ErrCredentialsRejected) {
			t.Errorf("request after the end of the session: %v, want ErrCredentialsRejected", err)
		}
		before := failuresSince(0)
		for _, err := range concurrently(c) {
			if !errors.Is(err, ErrCredentialsRejected) {
				t.Errorf("requests after the rejection: %v, want ErrCredentialsRejected", err)
			}
		}
		if sent := failuresSince(before); sent != 0 {
			t.Errorf("%d requests sent with the rejected credentials, want none", sent)
		}
		// a network error is not kept: the next request sends the credentials
		other, err := New(endpoint, BasicAuth("admin", "changed"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		canceled, cancelNow := context.WithCancel(ctx)
		cancelNow()
		if _, err = other.GetApplicationVersion(canceled); !errors.Is(err, context.Canceled) {
			t.Errorf("request with a canceled context: %v", err)
		}
		if _, err = other.GetApplicationVersion(ctx); err != nil {
			t.Errorf("request after a context error: %v", err)
		}
		// Logout ends the session: the next requests check the credentials again, one at a time
		if err = other.Logout(ctx); err != nil {
			t.Errorf("Logout: %v", err)
		}
		lock.Lock()
		password = "changed again"
		lock.Unlock()
		before = failuresSince(0)
		for _, err := range concurrently(other) {
			if !errors.Is(err, ErrCredentialsRejected) {
				t.Errorf("requests after a Logout and a password change: %v, want ErrCredentialsRejected", err)
			}
		}
		if sent := failuresSince(before); sent != 1 {
			t.Errorf("%d requests sent with the rejected credentials after a Logout, want 1", sent)
		}
	})

	t.Run("basic_session_behind_reverse_proxies", func(t *testing.T) {
		// round 10 (A1, B1, B2): behind a reverse proxy (TLS offloading), an answer of the proxy proves nothing about
		// the credentials: a text/plain "404 page not found" of a proxy written in Go (a route dropped while the
		// server restarts), a text/plain 502 / 503, a page; a proxy cookie left in the jar is not the session cookie;
		// a success that leaves no session cookie does not turn the jar check off for good
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		concurrently := func(c *Client, n int) (errs []error) {
			errs = make([]error, n)
			var wait sync.WaitGroup
			for index := range errs {
				wait.Add(1)
				go func() {
					defer wait.Done()
					_, errs[index] = c.GetApplicationVersion(ctx)
				}()
			}
			wait.Wait()
			return
		}
		// start serves the first request carrying the credentials with first (the proxy), the others with f
		start := func(t *testing.T, f *fakeBasicServer, password string,
			first func(w http.ResponseWriter, r *http.Request)) (c *Client, endpoint *url.URL) {
			t.Helper()
			var once sync.Once
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				used := false
				if r.Header.Get(authorizationHeader) != "" {
					once.Do(func() { used = true; first(w, r) })
				}
				if !used {
					f.ServeHTTP(w, r)
				}
			}))
			t.Cleanup(server.Close)
			endpoint, _ = url.Parse(server.URL)
			c, err := New(endpoint, BasicAuth("admin", password))
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			return
		}
		endSession := func(f *fakeBasicServer, password string) {
			f.lock.Lock()
			f.sessions, f.password = map[string]bool{}, password
			f.lock.Unlock()
		}
		proxyAnswers := map[string]func(w http.ResponseWriter, r *http.Request){
			"go_404": http.NotFound, // text/plain; charset=utf-8 "404 page not found"
			"html_404": func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(contentTypeHeader, "text/html")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, "<html><body>404 Not Found</body></html>")
			},
			"text_502": func(w http.ResponseWriter, r *http.Request) {
				writeServerError(w, http.StatusBadGateway, "Bad Gateway")
			},
			"text_503": func(w http.ResponseWriter, r *http.Request) { writeServerError(w, http.StatusServiceUnavailable, "") },
		}
		for name, answer := range proxyAnswers {
			// wrong credentials: the proxy answer keeps the requests serialized, a burst sends them once
			t.Run("not_opened_by_"+name, func(t *testing.T) {
				f := newFakeBasicServer("pa55")
				c, _ := start(t, f, "wrong", answer)
				if _, err := c.GetApplicationVersion(ctx); err == nil || errors.Is(err, ErrCredentialsRejected) {
					t.Fatalf("first request: %v, want the error of the proxy", err)
				}
				for _, err := range concurrently(c, 16) {
					if !errors.Is(err, ErrCredentialsRejected) {
						t.Errorf("concurrent request: %v, want ErrCredentialsRejected", err)
					}
				}
				if failures, _ := f.counts(); failures != 1 {
					t.Errorf("%d requests sent the rejected credentials, want 1", failures)
				}
			})
		}
		// round 11 (E2): the jar already holds the cookie of a session the server ended (a jar given with
		// WithHTTPClient): a page, a 5xx or the 403 of a ban still open nothing (the text/plain 404 of a Go proxy does,
		// a documented residual of BasicAuth)
		staleJarAnswers := map[string]func(w http.ResponseWriter, r *http.Request){
			"html_404": proxyAnswers["html_404"],
			"html_502": func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(contentTypeHeader, "text/html")
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, "<html><body>502 Bad Gateway</body></html>")
			},
			"text_502": proxyAnswers["text_502"],
			"ban_403": func(w http.ResponseWriter, r *http.Request) {
				writeServerError(w, http.StatusForbidden, "Your IP address has been banned after too many failed authentication attempts.")
			},
		}
		for name, answer := range staleJarAnswers {
			t.Run("not_opened_with_a_stale_jar_cookie_by_"+name, func(t *testing.T) {
				f := newFakeBasicServer("pa55")
				var once sync.Once
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					used := false
					if r.Header.Get(authorizationHeader) != "" {
						once.Do(func() { used = true; answer(w, r) })
					}
					if !used {
						f.ServeHTTP(w, r)
					}
				}))
				defer server.Close()
				endpoint, _ := url.Parse(server.URL)
				jar, _ := cookiejar.New(nil)
				jar.SetCookies(endpoint, []*http.Cookie{{Name: "SID", Value: "c3RhbGUgc2Vzc2lvbiBjb29raWUgdmFsdWU=", Path: "/"}})
				c, err := New(endpoint, BasicAuth("admin", "wrong"), WithHTTPClient(&http.Client{Jar: jar}))
				if err != nil {
					t.Fatalf("New: %v", err)
				}
				if _, err = c.GetApplicationVersion(ctx); err == nil || errors.Is(err, ErrCredentialsRejected) {
					t.Fatalf("first request: %v, want the error of the proxy", err)
				}
				for _, err := range concurrently(c, 16) {
					if !errors.Is(err, ErrCredentialsRejected) {
						t.Errorf("concurrent request: %v, want ErrCredentialsRejected", err)
					}
				}
				if failures, _ := f.counts(); failures != 1 {
					t.Errorf("%d requests sent the rejected credentials, want 1", failures)
				}
			})
		}
		// right credentials: a session opened after the proxy answer still ends with its cookie: once it expired,
		// a burst with a changed password sends the credentials once
		for _, name := range []string{"go_404", "text_200"} {
			t.Run("jar_check_kept_after_"+name, func(t *testing.T) {
				f := newFakeBasicServer("pa55")
				f.cookieLifetime = 2 * time.Second // Expires is written to the second
				answer := proxyAnswers[name]
				if name == "text_200" { // a maintenance text of a proxy answering an endpoint whose result is a text
					answer = func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set(contentTypeHeader, "text/plain")
						_, _ = io.WriteString(w, "maintenance")
					}
				}
				c, _ := start(t, f, "pa55", answer)
				_, _ = c.GetApplicationVersion(ctx) // the proxy
				if _, err := c.GetApplicationVersion(ctx); err != nil {
					t.Fatalf("request reaching the server: %v", err)
				}
				time.Sleep(f.cookieLifetime + 100*time.Millisecond) // the session cookie expires
				endSession(f, "changed")
				for _, err := range concurrently(c, 16) {
					if !errors.Is(err, ErrCredentialsRejected) {
						t.Errorf("request after the end of the session: %v, want ErrCredentialsRejected", err)
					}
				}
				if failures, _ := f.counts(); failures != 1 {
					t.Errorf("%d requests sent the rejected credentials, want 1", failures)
				}
			})
		}
		// the API errors of qBittorrent (they come with the session cookie) open the way to concurrent requests
		for _, status := range []int{http.StatusBadRequest, http.StatusMethodNotAllowed, http.StatusUnsupportedMediaType} {
			t.Run(fmt.Sprintf("opened_by_%d", status), func(t *testing.T) {
				f := newFakeBasicServer("pa55")
				c, _ := start(t, f, "pa55", func(w http.ResponseWriter, r *http.Request) {
					recorder := httptest.NewRecorder()
					f.ServeHTTP(recorder, r) // opens the session, sets its cookie
					for _, cookie := range recorder.Result().Cookies() {
						http.SetCookie(w, cookie)
					}
					writeServerError(w, status, "")
				})
				if _, err := c.GetApplicationVersion(ctx); !isHTTPStatus(err, status) {
					t.Fatalf("first request: %v, want the %d", err, status)
				}
				f.hold()
				done := make(chan error, 1)
				go func() { _, err := c.GetApplicationVersion(ctx); done <- err }()
				<-f.entered
				short, cancelShort := context.WithTimeout(ctx, 3*time.Second)
				_, err := c.GetApplicationVersion(short)
				cancelShort()
				close(f.release)
				if err != nil {
					t.Errorf("request while another one is in flight: %v (want it answered: the session is open)", err)
				}
				if err = <-done; err != nil {
					t.Errorf("held request: %v", err)
				}
			})
		}
		// a cookie of the proxy left in the jar (a sticky session) is not the session cookie
		t.Run("proxy_cookie_is_not_a_session", func(t *testing.T) {
			f := newFakeBasicServer("pa55")
			f.cookieLifetime = 2 * time.Second
			c, endpoint := start(t, f, "pa55", func(w http.ResponseWriter, r *http.Request) {
				http.SetCookie(w, &http.Cookie{Name: "route", Value: "backend-1", Path: "/", MaxAge: 3600})
				f.ServeHTTP(w, r)
			})
			if _, err := c.GetApplicationVersion(ctx); err != nil {
				t.Fatalf("first request: %v", err)
			}
			if len(c.client.Jar.Cookies(endpoint)) != 2 {
				t.Fatalf("jar: %v, want the session and the proxy cookies", c.client.Jar.Cookies(endpoint))
			}
			time.Sleep(f.cookieLifetime + 100*time.Millisecond)
			endSession(f, "changed")
			for _, err := range concurrently(c, 16) {
				if !errors.Is(err, ErrCredentialsRejected) {
					t.Errorf("request after the end of the session: %v", err)
				}
			}
			if failures, _ := f.counts(); failures != 1 {
				t.Errorf("%d requests sent the rejected credentials, want 1", failures)
			}
		})
		// a concurrent request meeting a rejection whose wait for loginLock ends with its context still closes the
		// session: the next burst sends the rejected credentials once
		t.Run("rejection_closes_the_session_when_the_lock_wait_ends", func(t *testing.T) {
			f := newFakeBasicServer("pa55")
			server := httptest.NewServer(f)
			t.Cleanup(server.Close)
			endpoint, _ := url.Parse(server.URL)
			c, err := New(endpoint, BasicAuth("admin", "pa55"))
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if _, err = c.GetApplicationVersion(ctx); err != nil {
				t.Fatalf("first request: %v", err)
			}
			endSession(f, "changed")                        // a server restart and a password change
			if err = c.loginLock.acquire(ctx); err != nil { // another goroutine logging in
				t.Fatal(err)
			}
			short, cancelShort := context.WithTimeout(ctx, 500*time.Millisecond)
			_, err = c.GetApplicationVersion(short)
			cancelShort()
			c.loginLock.release()
			if !errors.Is(err, ErrCredentialsRejected) {
				t.Fatalf("concurrent request: %v, want ErrCredentialsRejected", err)
			}
			before, _ := f.counts()
			for _, err := range concurrently(c, 16) {
				if !errors.Is(err, ErrCredentialsRejected) {
					t.Errorf("request after the rejection: %v", err)
				}
			}
			if failures, _ := f.counts(); failures-before != 1 {
				t.Errorf("%d requests sent the rejected credentials after the first rejection, want 1", failures-before)
			}
		})
	})

	t.Run("basic_session_opening_and_end", func(t *testing.T) {
		// round 9 (A1, A3, D1, E1–E4): BasicAuth requests run concurrently only while the client holds a session the
		// server opened for its credentials: opened by an answer proving that the server accepted them (a success,
		// an error of the API itself, a Login), not by an answer of something else (a ban, a proxy, a page, a network
		// error); ended with the session cookie in the jar (the server expires it with the session)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		newClient := func(t *testing.T, f *fakeBasicServer, password string) (c *Client, endpoint *url.URL) {
			t.Helper()
			server := httptest.NewServer(f)
			t.Cleanup(server.Close)
			endpoint, _ = url.Parse(server.URL)
			c, err := New(endpoint, BasicAuth("admin", password))
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			return
		}
		concurrently := func(c *Client, n int) (errs []error) {
			errs = make([]error, n)
			var wait sync.WaitGroup
			for index := range errs {
				wait.Add(1)
				go func() {
					defer wait.Done()
					_, errs[index] = c.GetApplicationVersion(ctx)
				}()
			}
			wait.Wait()
			return
		}
		// concurrentWhileHeld sends a request the server holds, then checks that another one is answered meanwhile
		// (not serialized under loginLock)
		concurrentWhileHeld := func(t *testing.T, f *fakeBasicServer, c *Client) {
			t.Helper()
			f.hold()
			done := make(chan error, 1)
			go func() { _, err := c.GetApplicationVersion(ctx); done <- err }()
			<-f.entered
			short, cancelShort := context.WithTimeout(ctx, 3*time.Second)
			_, err := c.GetApplicationVersion(short)
			cancelShort()
			close(f.release)
			if err != nil {
				t.Errorf("request while another one is in flight: %v (want it answered: the session is open)", err)
			}
			if err = <-done; err != nil {
				t.Errorf("held request: %v", err)
			}
		}
		t.Run("opened_by_an_accepting_answer", func(t *testing.T) {
			for _, first := range []string{"", "409", "404", "login"} {
				t.Run("first="+first, func(t *testing.T) {
					f := newFakeBasicServer("pa55")
					c, _ := newClient(t, f, "pa55")
					switch first {
					case "login":
						if err := c.Login(ctx); err != nil {
							t.Fatalf("Login: %v", err)
						}
					case "409", "404": // an API error answered once the session is open
						f.setFront(first)
						if _, err := c.GetApplicationVersion(ctx); !isHTTPStatus(err, map[string]int{"409": 409, "404": 404}[first]) {
							t.Fatalf("first request: %v, want the %s", err, first)
						}
					default:
						if _, err := c.GetApplicationVersion(ctx); err != nil {
							t.Fatalf("first request: %v", err)
						}
					}
					concurrentWhileHeld(t, f, c)
				})
			}
		})
		t.Run("serialized_without_session_cookie", func(t *testing.T) {
			// a reverse proxy removing the session cookie: every request opens a session of its own, checking the
			// credentials: they stay one at a time (a burst with rejected credentials sends them once)
			f := newFakeBasicServer("pa55")
			f.lock.Lock()
			f.noCookie = true
			f.lock.Unlock()
			c, _ := newClient(t, f, "pa55")
			if _, err := c.GetApplicationVersion(ctx); err != nil {
				t.Fatalf("first request: %v", err)
			}
			f.hold()
			done := make(chan error, 1)
			go func() { _, err := c.GetApplicationVersion(ctx); done <- err }()
			<-f.entered
			short, cancelShort := context.WithTimeout(ctx, 300*time.Millisecond)
			_, err := c.GetApplicationVersion(short)
			cancelShort()
			close(f.release)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("request while another one is in flight: %v, want it waiting (serialized)", err)
			}
			if err = <-done; err != nil {
				t.Errorf("held request: %v", err)
			}
		})
		t.Run("closed_after_an_answer_not_accepting", func(t *testing.T) {
			// the ban of the client IP (403, the credentials not checked), a proxy (502 page, unconfirmed 401), a portal
			// page, a network error, an AccessDenied 403: once the server checks the wrong credentials, 16 concurrent
			// requests send them once
			for _, first := range []string{"ban", "502", "unconfirmed401", "page", "close", "403"} {
				t.Run("first="+first, func(t *testing.T) {
					f := newFakeBasicServer("pa55")
					c, _ := newClient(t, f, "wrong")
					f.setFront(first)
					if _, err := c.GetApplicationVersion(ctx); err == nil || errors.Is(err, ErrCredentialsRejected) {
						t.Fatalf("first request: %v, want an error that is not a rejection", err)
					}
					for _, err := range concurrently(c, 16) {
						if !errors.Is(err, ErrCredentialsRejected) {
							t.Errorf("concurrent request: %v, want ErrCredentialsRejected", err)
						}
					}
					if failures, _ := f.counts(); failures != 1 {
						t.Errorf("%d requests sent the rejected credentials, want 1", failures)
					}
				})
			}
		})
		t.Run("closed_by_a_rejected_login", func(t *testing.T) {
			// a Login rejected while the session is open stops the requests (401 on ≥ 5.2, "Fails." on ≤ 5.1)
			for _, answer := range []string{"401", "Fails."} {
				t.Run(answer, func(t *testing.T) {
					f := newFakeBasicServer("pa55")
					c, _ := newClient(t, f, "pa55")
					if _, err := c.GetApplicationVersion(ctx); err != nil {
						t.Fatalf("first request: %v", err)
					}
					f.lock.Lock()
					f.password, f.loginFails = "changed", answer == "Fails."
					f.lock.Unlock()
					if err := c.Login(ctx); !errors.Is(err, ErrCredentialsRejected) {
						t.Fatalf("Login with a changed password: %v, want ErrCredentialsRejected", err)
					}
					before := f.requestCount()
					if _, err := c.GetApplicationVersion(ctx); !errors.Is(err, ErrCredentialsRejected) {
						t.Errorf("request after the rejected Login: %v, want ErrCredentialsRejected", err)
					}
					if after := f.requestCount(); after != before {
						t.Errorf("request after the rejected Login sent (%d requests), want none", after-before)
					}
				})
			}
		})
		t.Run("stale_parallel_rejection_not_recorded", func(t *testing.T) {
			// a rejection met on the parallel path is not recorded once a Login succeeded, or an answer accepted the
			// credentials, since the request was sent (the password changed back): the later requests are sent
			for _, reopen := range []string{"login", "accepting answer"} {
				t.Run(reopen, func(t *testing.T) {
					f := newFakeBasicServer("pa55")
					c, endpoint := newClient(t, f, "pa55")
					if _, err := c.GetApplicationVersion(ctx); err != nil {
						t.Fatalf("first request: %v", err)
					}
					f.hold()
					f.failHeld.Store(true)
					done := make(chan error, 1)
					go func() { _, err := c.GetApplicationVersion(ctx); done <- err }()
					<-f.entered
					if reopen == "login" {
						if err := c.Login(ctx); err != nil {
							t.Fatalf("Login: %v", err)
						}
					} else {
						// the session cookie expired: the next request opens a new session, alone
						c.client.Jar.SetCookies(endpoint, []*http.Cookie{{Name: "SID", Path: "/", MaxAge: -1}})
						if _, err := c.GetApplicationVersion(ctx); err != nil {
							t.Fatalf("request opening a new session: %v", err)
						}
					}
					close(f.release)
					if err := <-done; !errors.Is(err, ErrCredentialsRejected) {
						t.Fatalf("held request: %v, want ErrCredentialsRejected", err)
					}
					if _, err := c.GetApplicationVersion(ctx); err != nil {
						t.Errorf("request after a %s since the rejected request: %v, want it sent and answered", reopen, err)
					}
				})
			}
		})
		t.Run("session_cookie_expired", func(t *testing.T) {
			// D1: the server session ended with its cookie (the jar dropped it): a burst sends the credentials once,
			// whether the server rejects them (a changed password: one failed attempt) or accepts them (one session)
			for _, accepted := range []bool{true, false} {
				t.Run(fmt.Sprintf("accepted=%t", accepted), func(t *testing.T) {
					t.Parallel() // each one waits for a cookie to expire
					f := newFakeBasicServer("pa55")
					f.cookieLifetime = 2 * time.Second // Expires is written to the second: at least 1 s left for the first requests
					c, _ := newClient(t, f, "pa55")
					// a fresh client: the first answer stores the cookie before the waiting requests go
					for _, err := range concurrently(c, 40) {
						if err != nil {
							t.Fatalf("first requests: %v", err)
						}
					}
					if _, without := f.counts(); without != 1 {
						t.Fatalf("%d first requests without a session cookie, want 1", without)
					}
					time.Sleep(f.cookieLifetime + 100*time.Millisecond) // the cookie expires (its Expires date)
					f.lock.Lock()
					f.sessions, f.withoutSession = map[string]bool{}, 0 // and so does the session on the server
					if !accepted {
						f.password = "changed"
					}
					f.lock.Unlock()
					for _, err := range concurrently(c, 40) {
						if accepted && err != nil || !accepted && !errors.Is(err, ErrCredentialsRejected) {
							t.Errorf("request after the end of the session: %v", err)
						}
					}
					failures, without := f.counts()
					if accepted && (without != 1 || failures != 0) {
						t.Errorf("%d requests without a session cookie (want 1), %d failures (want 0)", without, failures)
					}
					if !accepted && failures != 1 {
						t.Errorf("%d requests sent the rejected credentials, want 1", failures)
					}
				})
			}
		})
	})

	t.Run("credentials_rejection_behind_error_pages", func(t *testing.T) {
		// A1 (round 7): behind a reverse proxy replacing the error pages of the server (nginx error_page, a WAF), the
		// 403 of a missing session answered to the confirmation request is a page (not text/plain): it confirms the
		// 401 all the same, as requestAttempt takes such a 403 for a missing session, whatever the 401 itself became.
		// Unconfirmed, every request would send a new failed login, feeding the server ban of the proxy IP
		var (
			lock   sync.Mutex
			logins int
		)
		qbittorrent := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { // qBittorrent ≥ 5.2, wrong credentials
			if _, _, basic := r.BasicAuth(); basic || strings.HasSuffix(r.URL.Path, "/auth/login") {
				lock.Lock()
				logins++
				lock.Unlock()
				writeServerError(w, http.StatusUnauthorized, "")
				return
			}
			writeServerError(w, http.StatusForbidden, "") // the 403 of a missing session
		})
		errorPages := func(statuses ...int) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				answer := httptest.NewRecorder()
				qbittorrent.ServeHTTP(answer, r)
				if slices.Contains(statuses, answer.Code) {
					w.Header().Set(contentTypeHeader, "text/html")
					w.WriteHeader(answer.Code)
					_, _ = fmt.Fprintf(w, "<html><body><h1>%d %s</h1><hr>nginx</body></html>", answer.Code, http.StatusText(answer.Code))
					return
				}
				maps.Copy(w.Header(), answer.Header())
				w.WriteHeader(answer.Code)
				_, _ = w.Write(answer.Body.Bytes())
			})
		}
		ctx := context.Background()
		for name, statuses := range map[string][]int{"403 pages": {http.StatusForbidden}, "401 and 403 pages": {http.StatusUnauthorized, http.StatusForbidden}} {
			server := httptest.NewServer(errorPages(statuses...))
			endpoint, _ := url.Parse(server.URL)
			explicit, err := New(endpoint, PasswordAuth("admin", "wrong"))
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			automatic, err := New(endpoint, PasswordAuth("admin", "wrong"))
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			basic, err := New(endpoint, BasicAuth("admin", "wrong"))
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			lock.Lock()
			logins = 0
			lock.Unlock()
			if err = explicit.Login(ctx); !errors.Is(err, ErrCredentialsRejected) || !isHTTPStatus(err, http.StatusUnauthorized) {
				t.Errorf("%s: Login: %v, want ErrCredentialsRejected wrapping the 401 HTTPError", name, err)
			}
			for range 3 { // one failed login, then the recorded rejection without any login
				if _, err = automatic.GetApplicationVersion(ctx); !errors.Is(err, ErrCredentialsRejected) {
					t.Errorf("%s: request needing an automatic login: %v, want ErrCredentialsRejected", name, err)
				}
			}
			if _, err = basic.GetApplicationVersion(ctx); !errors.Is(err, ErrCredentialsRejected) || !isHTTPStatus(err, http.StatusUnauthorized) {
				t.Errorf("%s: basic credentials: %v, want ErrCredentialsRejected wrapping the 401 HTTPError", name, err)
			}
			lock.Lock()
			if logins != 3 {
				t.Errorf("%s: %d failed attempts, want 3 (Login, one automatic login, the basic request)", name, logins)
			}
			lock.Unlock()
			server.Close()
		}
		// only the 403 of a missing session confirms a rejection: not another text/plain 403 (a Go reverse proxy
		// refusing the confirmation request with its own message)
		gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/auth/login") {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			http.Error(w, "access denied by the gateway policy", http.StatusForbidden)
		}))
		defer gateway.Close()
		endpoint, _ := url.Parse(gateway.URL)
		c, err := New(endpoint, PasswordAuth("admin", "pa55"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err = c.Login(ctx); errors.Is(err, ErrCredentialsRejected) || !isHTTPStatus(err, http.StatusUnauthorized) {
			t.Errorf("Login, the confirmation answered another 403: %v, want a plain 401 HTTPError", err)
		}
	})

	t.Run("credentials_rejection_keeps_proxy_cookie", func(t *testing.T) {
		// E4 (round 7): the confirmation request of a 401 carries the other cookies of the jar (the access cookie of
		// a reverse proxy): without it the proxy answers its 401 again and a real rejection is never confirmed (the
		// automatic logins would keep sending the wrong credentials, feeding the server ban)
		var (
			lock   sync.Mutex
			logins int
			probes []string
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			defer lock.Unlock()
			if access, err := r.Cookie("proxy_access"); err != nil || access.Value != "granted" {
				http.Error(w, "Unauthorized", http.StatusUnauthorized) // Go reverse proxy: text/plain 401
				return
			}
			switch {
			case strings.HasSuffix(r.URL.Path, "/auth/login"):
				logins++
				writeServerError(w, http.StatusUnauthorized, "") // qBittorrent ≥ 5.2 refusing the credentials
			case strings.HasSuffix(r.URL.Path, "/app/webapiVersion"):
				probes = append(probes, r.Header.Get("Cookie"))
				writeServerError(w, http.StatusForbidden, "") // no session
			default:
				writeServerError(w, http.StatusForbidden, "")
			}
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		jar, _ := cookiejar.New(nil)
		jar.SetCookies(endpoint, []*http.Cookie{{Name: "proxy_access", Value: "granted", Path: "/"}})
		c, err := New(endpoint, PasswordAuth("admin", "wrong"), WithHTTPClient(&http.Client{Jar: jar}))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		if err = c.Login(ctx); !errors.Is(err, ErrCredentialsRejected) {
			t.Fatalf("Login behind a cookie proxy with wrong credentials: %v, want ErrCredentialsRejected", err)
		}
		// the rejection is recorded: the automatic login does not send the wrong credentials again
		if _, err = c.GetApplicationVersion(ctx); !errors.Is(err, ErrCredentialsRejected) {
			t.Errorf("request after the rejection: %v, want ErrCredentialsRejected", err)
		}
		lock.Lock()
		defer lock.Unlock()
		if logins != 1 {
			t.Errorf("%d logins, want 1", logins)
		}
		if len(probes) != 1 || probes[0] != "proxy_access=granted" {
			t.Errorf("confirmation request cookies %q, want [proxy_access=granted]", probes)
		}
	})

	t.Run("login_unexpected_answer", func(t *testing.T) {
		// E5 (round 7): a login answered 200 with an unexpected text (a proxy page served as text/plain) is not a
		// successful login: no session is taken over, the error says so (not a rejection of the credentials)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			_, _ = io.WriteString(w, "Please sign in to the gateway")
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, PasswordAuth("admin", "pa55"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err = c.Login(context.Background()); err == nil || errors.Is(err, ErrCredentialsRejected) || !strings.Contains(err.Error(), "unexpected server response") {
			t.Errorf("Login answered with an unexpected text: %v, want an unexpected response error (not a rejection)", err)
		}
		if c.loginsDone() != 0 || c.loginRejection != nil {
			t.Errorf("%d logins counted as successful (want 0), rejection %v (want none)", c.loginsDone(), c.loginRejection)
		}
	})

	t.Run("relogin_ends_session_behind_error_pages", func(t *testing.T) {
		// A2 (round 7): the automatic login replacing a session after the bare "Forbidden" of a missing session does
		// not end it (it is dead), but after the error page of a reverse proxy (taken for a missing session) the
		// session may be alive, e.g. an AccessDenied error of the server hidden by the page: the login ends it, as
		// Login does (one auth/logout, carrying the replaced session cookie only)
		var (
			lock     sync.Mutex
			logins   int
			logouts  []string
			sessions = map[string]bool{}
			denyOnce bool // the next request gets a 403 page while its session is alive
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			defer lock.Unlock()
			switch {
			case strings.HasSuffix(r.URL.Path, "/auth/login"):
				logins++
				sid := base64.StdEncoding.EncodeToString([]byte(strings.Repeat(string(rune('a'+logins)), 24)))
				sessions[sid] = true
				http.SetCookie(w, &http.Cookie{Name: "SID", Value: sid, Path: "/"})
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "Ok.")
			case strings.HasSuffix(r.URL.Path, "/auth/logout"):
				logouts = append(logouts, r.Header.Get("Cookie"))
				if cookie, err := r.Cookie("SID"); err == nil && sessions[cookie.Value] {
					delete(sessions, cookie.Value)
					w.WriteHeader(http.StatusOK)
					return
				}
				writeServerError(w, http.StatusForbidden, "")
			case denyOnce:
				denyOnce = false
				w.Header().Set(contentTypeHeader, "text/html")
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, "<html><body>403 Forbidden</body></html>")
			default:
				if cookie, err := r.Cookie("SID"); err != nil || !sessions[cookie.Value] {
					writeServerError(w, http.StatusForbidden, "")
					return
				}
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "v5.3.1")
			}
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, PasswordAuth("admin", "pa55"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		state := func() (sentLogouts []string, live int) {
			lock.Lock()
			defer lock.Unlock()
			return slices.Clone(logouts), len(sessions)
		}
		if _, err = c.GetApplicationVersion(ctx); err != nil { // automatic login (no session yet)
			t.Fatalf("GetApplicationVersion: %v", err)
		}
		lock.Lock()
		clear(sessions) // the session expires: the bare "Forbidden"
		lock.Unlock()
		if _, err = c.GetApplicationVersion(ctx); err != nil { // automatic login of an expired session
			t.Fatalf("GetApplicationVersion: %v", err)
		}
		if sent, live := state(); len(sent) != 0 || live != 1 {
			t.Errorf("automatic logins after the bare Forbidden: auth/logout %q (want none), %d live sessions (want 1)", sent, live)
		}
		lock.Lock()
		denyOnce = true // a 403 page on a live session
		lock.Unlock()
		if _, err = c.GetApplicationVersion(ctx); err != nil { // automatic login, then the request replayed
			t.Fatalf("GetApplicationVersion: %v", err)
		}
		if sent, live := state(); len(sent) != 1 || !strings.HasPrefix(sent[0], "SID=") || live != 1 {
			t.Errorf("automatic login after a 403 page: auth/logout %q (want one, carrying the replaced SID), %d live sessions (want 1)", sent, live)
		}
		if err = c.Login(ctx); err != nil { // replaces a live session: one more logout, for the old SID
			t.Fatalf("Login: %v", err)
		}
		if sent, live := state(); len(sent) != 2 || !strings.HasPrefix(sent[1], "SID=") || live != 1 {
			t.Errorf("Login: auth/logout %q (want two, each carrying a replaced SID), %d live sessions (want 1)", sent, live)
		}
	})

	t.Run("late_cookie_of_an_ended_session", func(t *testing.T) {
		// A3 (round 7): the answer to a request sent with the cookie of a session before a Login replaced it can set
		// that cookie again once the Login stored the new one (qBittorrent ≥ 5.2 refreshes the session cookie after a
		// change of the WebUI settings): the jar must keep the session of the Login, not the ended one (the next
		// request would log in again, leaving the session of the Login open on the server)
		var (
			lock     sync.Mutex
			logins   int
			sessions = map[string]bool{}
			arrived  = make(chan struct{})
			release  = make(chan struct{})
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cookie, cookieErr := r.Cookie("SID")
			switch {
			case strings.HasSuffix(r.URL.Path, "/auth/login"):
				lock.Lock()
				logins++
				sid := base64.StdEncoding.EncodeToString([]byte(strings.Repeat(string(rune('a'+logins)), 24)))
				sessions[sid] = true
				lock.Unlock()
				http.SetCookie(w, &http.Cookie{Name: "SID", Value: sid, Path: "/"})
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "Ok.")
				return
			case strings.HasSuffix(r.URL.Path, "/auth/logout"):
				lock.Lock()
				if cookieErr == nil {
					delete(sessions, cookie.Value)
				}
				lock.Unlock()
				return
			}
			lock.Lock()
			valid := cookieErr == nil && sessions[cookie.Value]
			lock.Unlock()
			if !valid {
				writeServerError(w, http.StatusForbidden, "")
				return
			}
			if strings.HasSuffix(r.URL.Path, "/torrents/createTags") { // in flight while Login replaces the session
				close(arrived)
				<-release
				http.SetCookie(w, &http.Cookie{Name: "SID", Value: cookie.Value, Path: "/"}) // the refresh of its session
				return
			}
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			_, _ = io.WriteString(w, "v5.3.1")
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, PasswordAuth("admin", "pa55"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err = c.GetApplicationVersion(ctx); err != nil { // automatic login
			t.Fatalf("GetApplicationVersion: %v", err)
		}
		inFlight := make(chan error, 1)
		go func() { inFlight <- c.CreateTags(ctx, []string{"t"}) }()
		<-arrived
		if err = c.Login(ctx); err != nil { // replaces (and ends) the session of the request in flight
			t.Fatalf("Login: %v", err)
		}
		close(release)
		if err = <-inFlight; err != nil {
			t.Fatalf("CreateTags: %v", err)
		}
		if _, err = c.GetApplicationVersion(ctx); err != nil {
			t.Fatalf("GetApplicationVersion: %v", err)
		}
		lock.Lock()
		defer lock.Unlock()
		if logins != 2 || len(sessions) != 1 {
			t.Errorf("%d logins (want 2: the automatic one, Login), %d live sessions (want 1)", logins, len(sessions))
		}
	})

	t.Run("session_id_with_plus_and_slash", func(t *testing.T) {
		// E3 (round 7): a session ID of qBittorrent is standard base64 (WebApplication::generateSid): about 64 % of
		// them hold a "+" or a "/". The cookie of a server naming it otherwise (WebAPI\SessionCookieName, ≤ 5.1) must
		// be learnt whatever its value, or the next Login carries the session cookie (the server skips the
		// credentials check)
		sid := base64.StdEncoding.EncodeToString([]byte{0xfb, 0xff, 0xbf, 0xfb, 0xff, 0xbf, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18})
		if !strings.ContainsAny(sid, "+") || !strings.ContainsAny(sid, "/") || len(sid) != sessionIDLength {
			t.Fatalf("bad fixture %q", sid)
		}
		var (
			lock         sync.Mutex
			loginCookies []string
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			defer lock.Unlock()
			if !strings.HasSuffix(r.URL.Path, "/auth/login") {
				writeServerError(w, http.StatusForbidden, "")
				return
			}
			loginCookies = append(loginCookies, r.Header.Get("Cookie"))
			http.SetCookie(w, &http.Cookie{Name: "MYSID", Value: sid, Path: "/"})
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			_, _ = io.WriteString(w, "Ok.")
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, PasswordAuth("admin", "pa55"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		for range 2 {
			if err = c.Login(context.Background()); err != nil {
				t.Fatalf("Login: %v", err)
			}
		}
		lock.Lock()
		defer lock.Unlock()
		if len(loginCookies) != 2 || loginCookies[1] != "" {
			t.Errorf("cookies of the logins %q: the second Login carried the session cookie", loginCookies)
		}
		if !c.isSessionCookie("MYSID") {
			t.Errorf("MYSID (value %q) not learnt as a session cookie", sid)
		}
	})

	t.Run("foreign_response_error_redacted", func(t *testing.T) {
		// E2 (round 7): the error of a web page answer (or of an invalid Content-Type) never holds the endpoint
		// query (a token a reverse proxy requires)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/app/version") {
				w.Header().Set(contentTypeHeader, "text/html")
				_, _ = io.WriteString(w, "<html>SSO login</html>")
				return
			}
			w.Header().Set(contentTypeHeader, "application/octet-stream")
			_, _ = io.WriteString(w, "binary")
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL + "/?token=s3cr3t-t0ken")
		c, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		if _, err = c.GetApplicationVersion(ctx); err == nil || !strings.Contains(err.Error(), "web page") || strings.Contains(err.Error(), "s3cr3t") {
			t.Errorf("web page answer: error %v (must exist, without the endpoint query)", err)
		}
		if _, err = c.GetBuildInfo(ctx); err == nil || !strings.Contains(err.Error(), "unexpected") || strings.Contains(err.Error(), "s3cr3t") {
			t.Errorf("invalid Content-Type answer: error %v (must exist, without the endpoint query)", err)
		}
	})

	t.Run("metadata_source_sent_as_by_add", func(t *testing.T) {
		// B1 (round 7): qBittorrent ≥ 5.3.1 finds the metadata FetchTorrentMetadata holds for an http(s) source by
		// the exact text: AddNewTorrents sends the URL of the same source as FetchTorrentMetadata (the spaces, non
		// ASCII characters and "|" of its query percent-encoded too)
		var (
			lock sync.Mutex
			sent []string
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			defer lock.Unlock()
			if strings.HasSuffix(r.URL.Path, "/torrents/fetchMetadata") {
				sent = append(sent, r.PostFormValue("source"))
				w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
				_, _ = io.WriteString(w, "{}")
				return
			}
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			sent = append(sent, r.FormValue("urls"))
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			_, _ = io.WriteString(w, "Ok.")
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		// B1 (round 8): the path and the fragment as given, not as url.URL.String escapes them once decoded ("'",
		// "(", "!", "*", "[" and an escaped "/" kept as they are next to a space or a non ASCII character)
		for source, want := range map[string]string{
			"http://example.com/a b/é.torrent?name=a b&lang=é|fr": "http://example.com/a%20b/%C3%A9.torrent?name=a%20b&lang=%C3%A9%7Cfr",
			"http://example.com/Don't Stop (2021).torrent":        "http://example.com/Don't%20Stop%20(2021).torrent",
			"http://example.com/Amélie(2001).torrent":             "http://example.com/Am%C3%A9lie(2001).torrent",
			"http://example.com/a[1] b":                           "http://example.com/a[1]%20b",
			"http://example.com/a*b!c d":                          "http://example.com/a*b!c%20d",
			"http://example.com/a%2Fb c":                          "http://example.com/a%2Fb%20c",
			"http://example.com/x.torrent#a'b c":                  "http://example.com/x.torrent#a'b%20c",
			`http://example.com/a"b<c>\d^e{f}g|h.torrent`:         "http://example.com/a%22b%3Cc%3E%5Cd%5Ee%7Bf%7Dg%7Ch.torrent",
		} {
			lock.Lock()
			sent = nil
			lock.Unlock()
			if _, err = c.FetchTorrentMetadata(ctx, source, ""); err != nil {
				t.Fatalf("FetchTorrentMetadata: %v", err)
			}
			sourceURL, err := url.Parse(source)
			if err != nil {
				t.Fatalf("url.Parse: %v", err)
			}
			if _, err = c.AddNewTorrents(ctx, nil, []*url.URL{sourceURL}, nil); err != nil {
				t.Fatalf("AddNewTorrents: %v", err)
			}
			lock.Lock()
			if len(sent) != 2 || sent[0] != want || sent[1] != want {
				t.Errorf("sources sent by FetchTorrentMetadata and AddNewTorrents for %q: %q, want both %q", source, sent, want)
			}
			lock.Unlock()
		}
	})

	t.Run("session_cookie_learning", func(t *testing.T) {
		// A5: only a cookie a successful login created, its value shaped like a session ID, is learnt as a session
		// cookie (left out of the later logins): not a cookie a proxy sets on any answer (a sticky SERVERID), nor one
		// it sets on the answer of a refused login
		antiBot := base64.StdEncoding.EncodeToString([]byte("proxy anti-bot cookie 01")) // shaped like a session ID
		var (
			lock         sync.Mutex
			password     = "wrong"
			loginCookies []string
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			defer lock.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "SERVERID", Value: "backend1", Path: "/"}) // sticky load balancing
			if !strings.HasSuffix(r.URL.Path, "/auth/login") {
				writeServerError(w, http.StatusForbidden, "")
				return
			}
			var names []string
			for _, sent := range r.Cookies() {
				names = append(names, sent.Name)
			}
			slices.Sort(names)
			loginCookies = append(loginCookies, strings.Join(names, ","))
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			if r.PostFormValue("password") != password {
				http.SetCookie(w, &http.Cookie{Name: "anti_bot", Value: antiBot, Path: "/"})
				_, _ = io.WriteString(w, "Fails.") // qBittorrent ≤ 5.1
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "MYSID", Value: base64.StdEncoding.EncodeToString(make([]byte, 24)), Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, PasswordAuth("admin", "pa55"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		if err = c.Login(ctx); !errors.Is(err, ErrCredentialsRejected) {
			t.Fatalf("refused Login: %v", err)
		}
		lock.Lock()
		password = "pa55"
		lock.Unlock()
		for range 2 {
			if err = c.Login(ctx); err != nil {
				t.Fatalf("Login: %v", err)
			}
		}
		// a client whose first request is a successful login: the sticky cookie set on its answer is no session ID
		first, err := New(endpoint, PasswordAuth("admin", "pa55"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		for range 2 {
			if err = first.Login(ctx); err != nil {
				t.Fatalf("Login: %v", err)
			}
		}
		lock.Lock()
		defer lock.Unlock()
		if want := []string{"", "SERVERID,anti_bot", "SERVERID,anti_bot", "", "SERVERID"}; !slices.Equal(loginCookies, want) {
			t.Errorf("cookies of the logins: %q, want %q (only MYSID left out)", loginCookies, want)
		}
		for _, client := range []*Client{c, first} {
			if !client.isSessionCookie("MYSID") || client.isSessionCookie("SERVERID") || client.isSessionCookie("anti_bot") {
				t.Errorf("session cookies learnt: %v", client.sessionCookieNames)
			}
		}
	})

	t.Run("relogin_releases_connections", func(t *testing.T) {
		// E1: the 403 answered to a request on an expired session (here a 10 KiB error page of a reverse proxy, more
		// than the 4 KiB kept as message) is read and closed before the automatic login: its connection goes back
		// to the pool, each expiry does not leak a connection (nor its goroutines)
		var (
			lock     sync.Mutex
			sessions = map[string]bool{}
			logins   int
			open     atomic.Int64
		)
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			defer lock.Unlock()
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
				w.Header().Set(contentTypeHeader, "text/html") // not text/plain: taken for a missing session
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, strings.Repeat("<p>forbidden</p>", 640))
				return
			}
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			_, _ = io.WriteString(w, "v5.3.1")
		}))
		server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
			switch state {
			case http.StateNew:
				open.Add(1)
			case http.StateClosed, http.StateHijacked:
				open.Add(-1)
			}
		}
		server.Start()
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, PasswordAuth("admin", "pa55"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		const expiries = 20
		for range expiries {
			if _, err = c.GetApplicationVersion(ctx); err != nil {
				t.Fatalf("GetApplicationVersion: %v", err)
			}
			lock.Lock()
			clear(sessions) // the session expires: the next request gets the 403 page
			lock.Unlock()
		}
		// the connections left open are the idle ones of the pool (how many depends on the timing: a connection goes
		// back to the pool asynchronously): once they are closed, none is left, a leaked 403 body keeps its own busy
		c.client.CloseIdleConnections() // the transport the requests and the logins share
		for deadline := time.Now().Add(5 * time.Second); open.Load() > 0 && time.Now().Before(deadline); {
			time.Sleep(20 * time.Millisecond) // the server sees the closed connections
		}
		lock.Lock()
		sent := logins
		lock.Unlock()
		if connections := open.Load(); sent != expiries || connections != 0 {
			t.Errorf("%d logins for %d expiries, %d connections still open once the idle ones are closed (the 403 answers are leaked)", sent, expiries, connections)
		}
	})

	t.Run("lock_waits_end_with_context", func(t *testing.T) {
		// A3: a goroutine waiting for the login, the peers request or the key rotation of another goroutine
		// gives up when its context ends (a sync.Mutex wait ignored it)
		release := make(chan struct{})
		var (
			lock     sync.Mutex
			sessions = map[string]bool{}
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/auth/login"):
				<-release // a slow login
				lock.Lock()
				sid := fmt.Sprintf("sid%d", len(sessions)+1)
				sessions[sid] = true
				lock.Unlock()
				http.SetCookie(w, &http.Cookie{Name: "SID", Value: sid, Path: "/"})
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "Ok.")
			case strings.HasSuffix(r.URL.Path, "/sync/torrentPeers"):
				<-release
				w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
				_, _ = io.WriteString(w, `{"rid":1,"full_update":true,"peers":{},"show_flags":false}`)
			case strings.HasSuffix(r.URL.Path, "/app/rotateAPIKey"):
				<-release
				w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
				_, _ = io.WriteString(w, `{"apiKey":"qbt_rotated"}`)
			default:
				cookie, err := r.Cookie("SID")
				lock.Lock()
				valid := r.Header.Get(authorizationHeader) != "" || (err == nil && sessions[cookie.Value])
				lock.Unlock()
				if !valid {
					writeServerError(w, http.StatusForbidden, "")
					return
				}
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "v5.3.1")
			}
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		password, err := New(endpoint, PasswordAuth("admin", "pa55"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		key, err := New(endpoint, APIKeyAuth("qbt_key"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		holders := []func(){ // each one holds a lock until release is closed
			func() { _ = password.Login(context.Background()) },
			func() {
				_, _ = key.SyncTorrentPeers(context.Background(), &TorrentPeers{Hash: strings.Repeat("a", 40)})
			},
			func() { _, _ = key.RotateAPIKey(context.Background()) },
		}
		var holding sync.WaitGroup
		for _, hold := range holders {
			holding.Add(1)
			go func() {
				defer holding.Done()
				hold()
			}()
		}
		time.Sleep(200 * time.Millisecond) // the holders took the locks
		for name, wait := range map[string]func(ctx context.Context) error{
			"Login":           func(ctx context.Context) error { return password.Login(ctx) },
			"automatic login": func(ctx context.Context) error { _, err := password.GetApplicationVersion(ctx); return err },
			"SyncTorrentPeers": func(ctx context.Context) error {
				_, err := key.SyncTorrentPeers(ctx, &TorrentPeers{Hash: strings.Repeat("b", 40)})
				return err
			},
			"GetTorrentPeersDelta": func(ctx context.Context) error {
				_, err := key.GetTorrentPeersDelta(ctx, strings.Repeat("b", 40), 0)
				return err
			},
			"RotateAPIKey": func(ctx context.Context) error { _, err := key.RotateAPIKey(ctx); return err },
		} {
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			start := time.Now()
			err := wait(ctx)
			elapsed := time.Since(start)
			cancel()
			if !errors.Is(err, context.DeadlineExceeded) || elapsed > time.Second {
				t.Errorf("%s waiting for a held lock with a 100ms deadline: %v after %v", name, err, elapsed)
			}
		}
		close(release)
		holding.Wait()
		// a context ended before any wait: the login is not sent (no login of another goroutine to wait for)
		cancelled, cancelNow := context.WithCancel(context.Background())
		cancelNow()
		if err = password.Login(cancelled); !errors.Is(err, context.Canceled) || err.Error() != "login not sent: context canceled" {
			t.Errorf("Login with a cancelled context: %v", err)
		}
		// the locks still work, and a context error recorded no rejection
		if _, err = password.GetApplicationVersion(context.Background()); err != nil || password.loginRejection != nil {
			t.Errorf("request after the waits: %v (rejection %v)", err, password.loginRejection)
		}
		if _, err = key.SyncTorrentPeers(context.Background(), &TorrentPeers{Hash: strings.Repeat("a", 40)}); err != nil {
			t.Errorf("SyncTorrentPeers after the waits: %v", err)
		}
		if rotated, err := key.RotateAPIKey(context.Background()); err != nil || rotated != "qbt_rotated" || key.currentAPIKey() != "qbt_rotated" {
			t.Errorf("RotateAPIKey after the waits: %q, %v", rotated, err)
		}
	})

	t.Run("default_timeouts_and_pointer_helpers", func(t *testing.T) {
		endpoint, _ := url.Parse("http://127.0.0.1:1")
		c, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		// the default HTTP client: a frozen server fails the calls after 30 s of waiting for the headers
		if transport, isTransport := c.client.Transport.(*http.Transport); !isTransport || transport.ResponseHeaderTimeout != 30*time.Second ||
			c.client.Timeout != 0 {
			t.Errorf("default HTTP client: %+v", c.client)
		}
		// A2: the idle connections are closed before the server drops them (7 s on every v5 server, server.cpp
		// KEEP_ALIVE_DURATION): a POST sent on a connection the server is closing fails with an EOF
		const serverKeepAlive = 7 * time.Second
		if transport, isTransport := c.client.Transport.(*http.Transport); !isTransport || transport.IdleConnTimeout <= 0 ||
			transport.IdleConnTimeout >= serverKeepAlive-time.Second {
			t.Errorf("default HTTP client: idle connections kept %v, want less than the %v of the server", transport.IdleConnTimeout, serverKeepAlive)
		}
		// a transport of its own (not http.DefaultTransport, nor the one of another Client), configured as the
		// standard one: proxies from the environment, dial and TLS handshake timeouts, HTTP/2
		other, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if transport, isTransport := c.client.Transport.(*http.Transport); !isTransport || transport == http.DefaultTransport ||
			transport == other.client.Transport || transport.Proxy == nil || transport.DialContext == nil ||
			transport.TLSHandshakeTimeout <= 0 || !transport.ForceAttemptHTTP2 || transport.MaxIdleConnsPerHost < 2 {
			t.Errorf("default HTTP client: transport shared or not configured as http.DefaultTransport: %+v", c.client.Transport)
		}
		// round 11 (E3): the values of http.DefaultTransport, but the documented ones (idle connections per host,
		// idle and response header timeouts)
		if transport, std := c.client.Transport.(*http.Transport), http.DefaultTransport.(*http.Transport); transport.TLSHandshakeTimeout != std.TLSHandshakeTimeout ||
			transport.ExpectContinueTimeout != std.ExpectContinueTimeout || transport.MaxIdleConns != std.MaxIdleConns ||
			transport.MaxIdleConnsPerHost != runtime.GOMAXPROCS(0)+1 {
			t.Errorf("default HTTP client: transport %+v differs from http.DefaultTransport %+v", transport, std)
		}
		// round 11 (E4): the User-Agent sent on the wire, the default one and the one of WithUserAgent
		var agentLock sync.Mutex
		var agents []string
		agentServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			agentLock.Lock()
			agents = append(agents, r.Header.Get("User-Agent"))
			agentLock.Unlock()
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			_, _ = io.WriteString(w, "v5.3.1")
		}))
		defer agentServer.Close()
		agentEndpoint, _ := url.Parse(agentServer.URL)
		for _, tc := range []struct {
			options []ClientOption
			want    string
		}{{nil, "github.com/hekmon/go-qbittorrent-webapi/v2"}, {[]ClientOption{WithUserAgent("my-app/1.0")}, "my-app/1.0"}} {
			agentClient, err := New(agentEndpoint, NoAuth(), tc.options...)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			agentLock.Lock()
			agents = nil
			agentLock.Unlock()
			if _, err = agentClient.GetApplicationVersion(context.Background()); err != nil {
				t.Fatalf("GetApplicationVersion: %v", err)
			}
			agentLock.Lock()
			if len(agents) != 1 || agents[0] != tc.want {
				t.Errorf("User-Agent sent %q, want %q", agents, tc.want)
			}
			agentLock.Unlock()
		}
		// a client given to WithHTTPClient is used as is
		custom := &http.Transport{}
		if c, err = New(endpoint, NoAuth(), WithHTTPClient(&http.Client{Transport: custom})); err != nil {
			t.Fatalf("New: %v", err)
		}
		if c.client.Transport != custom || custom.ResponseHeaderTimeout != 0 {
			t.Errorf("custom HTTP client changed: %+v", custom)
		}
		speed := SpeedFromBytes(2048)
		if pointer := speed.Ptr(); pointer == &speed || *pointer != speed {
			t.Error("Speed.Ptr does not return a copy")
		}
		size := cunits.ImportInBytes(4096)
		if pointer := Bits(size); pointer == &size || *pointer != size {
			t.Error("Bits does not return a copy")
		}
	})

	t.Run("torrent_sort_keys", func(t *testing.T) {
		// every key of torrents/info, except the lists added on request (files, trackers) and the keys only
		// sync/maindata sends
		keys := make(map[string]bool, len(torrentSortKeys))
		for _, key := range torrentSortKeys {
			keys[string(key)] = true
		}
		syncOnly := []string{"has_tracker_warning", "has_tracker_error", "has_other_announce_error", "files", "trackers"}
		for key := range encodedKeys(t, TorrentInfo{Files: []TorrentContent{{}}, Trackers: []TorrentTracker{{}}}) {
			if keys[key] == slices.Contains(syncOnly, key) {
				t.Errorf("wire key %q: sort constant %v", key, keys[key])
			}
			delete(keys, key)
		}
		if len(keys) != 0 || len(torrentSortKeys) != 67 {
			t.Errorf("sort constants without wire key: %v (%d constants)", keys, len(torrentSortKeys))
		}
		if filters := (TorrentListFilters{Sort: TorrentSortKeyDownloadSpeed.Ptr()}).getLowLevelRepr(); filters["sort"] != "dlspeed" || len(filters) != 1 {
			t.Errorf("sort filter: %v", filters)
		}
	})

	t.Run("info_hashes", func(t *testing.T) {
		// magnet URIs of bare hashes, as the server builds them (TorrentDescriptor::parse)
		const (
			v1Hash   = "dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c"
			v1Base32 = "3WBFL3G4PSSV7MF37AJSHWDQMLNR63I4"
			v2Hash   = "90d4589ab160e37d52db799333641bb4d7dfd9903bed53e16b15740d3ec16ff3"
		)
		// B N2: libtorrent reads "magnet:?" in lower case only (url.Parse writes the scheme so, not a hand-built URL)
		if hashes, err := MagnetURIInfoHashes(&url.URL{Scheme: "MAGNET", RawQuery: "xt=urn:btih:" + v1Hash}); err == nil {
			t.Errorf("MagnetURIInfoHashes of an upper case scheme = %+v, libtorrent refuses it", hashes)
		}
		if parsed, _ := url.Parse("MAGNET:?xt=urn:btih:" + v1Hash); parsed == nil {
			t.Error("url.Parse failed")
		} else if hashes, err := MagnetURIInfoHashes(parsed); err != nil || hashes.V1 != v1Hash {
			t.Errorf("MagnetURIInfoHashes of a parsed upper case scheme: %+v, %v", hashes, err)
		}
		for hash, want := range map[string]string{
			v1Hash:                    "magnet:?xt=urn:btih:" + v1Hash,
			strings.ToUpper(v1Hash):   "magnet:?xt=urn:btih:" + strings.ToUpper(v1Hash),
			v1Base32:                  "magnet:?xt=urn:btih:" + v1Base32,
			strings.ToLower(v1Base32): "magnet:?xt=urn:btih:" + strings.ToLower(v1Base32),
			v2Hash:                    "magnet:?xt=urn:btmh:1220" + v2Hash,
		} {
			magnet, err := MagnetURIFromInfoHash(hash)
			if err != nil || magnet.String() != want {
				t.Errorf("MagnetURIFromInfoHash(%q) = %v, %v; want %s", hash, magnet, err, want)
				continue
			}
			if parsed, err := url.Parse(magnet.String()); err != nil || !reflect.DeepEqual(parsed, magnet) {
				t.Errorf("magnet %s does not parse back: %v", magnet, err)
			}
			hashes, err := MagnetURIInfoHashes(magnet)
			wantHashes := InfoHashes{V1: v1Hash}
			if hash == v2Hash {
				wantHashes = InfoHashes{V2: v2Hash}
			}
			if err != nil || hashes != wantHashes {
				t.Errorf("MagnetURIInfoHashes(%s) = %+v, %v; want %+v", magnet, hashes, err, wantHashes)
			}
		}
		for _, invalid := range []string{"", "xyz", v1Hash[:39], v1Hash + "0", " " + v1Hash, "3WBFL3G4PSSV7MF37AJSHWDQMLNR63I1", v2Hash[:63] + "g", v1Base32[:31]} {
			if magnet, err := MagnetURIFromInfoHash(invalid); err == nil {
				t.Errorf("MagnetURIFromInfoHash(%q) = %v, expected an error", invalid, magnet)
			}
		}
		for raw, want := range map[string]InfoHashes{
			"magnet:?xt=urn:btih:" + v1Hash + "&xt=urn:btmh:1220" + v2Hash + "&dn=Hybrid":              {V1: v1Hash, V2: v2Hash},
			"magnet:?dn=x&XT=urn:btih:" + strings.ToUpper(v1Hash) + "&xt=urn:btih:" + v1Base32:         {V1: v1Hash},
			"MAGNET:?xt=urn:btmh:1220" + strings.ToUpper(v2Hash) + "&xt=urn:ed2k:31d6cfe0d16ae931b73c": {V2: v2Hash},
		} {
			magnet, _ := url.Parse(raw)
			if hashes, err := MagnetURIInfoHashes(magnet); err != nil || hashes != want {
				t.Errorf("MagnetURIInfoHashes(%s) = %+v, %v; want %+v", raw, hashes, err, want)
			}
		}
		// B3: the parameters as libtorrent reads them (magnet_uri.cpp, parse_magnet_uri): a ".<digits>" suffix
		// stripped from the name, the name in any case, the value decoded when it holds a "%", "1" read as "I" in
		// a base32 hash
		for raw, want := range map[string]InfoHashes{
			"magnet:?xt.1=urn:btih:" + v1Hash:                                                 {V1: v1Hash},
			"magnet:?xt.=urn:btih:" + v1Hash:                                                  {V1: v1Hash},
			"magnet:?XT.2=urn:btmh:1220" + v2Hash + "&xt.1=urn:btih:" + v1Hash:                {V1: v1Hash, V2: v2Hash},
			"magnet:?xt=urn%3Abtih%3A" + v1Hash:                                               {V1: v1Hash},
			"magnet:?xt=urn:btih:" + strings.ReplaceAll(v1Base32, "I", "1"):                   {V1: v1Hash},
			"magnet:?xt=urn:btih:" + v1Hash + "&xt=urn:sha1:YNCKHTQCWBTRNJIV4WNAE52SJUQCZO5C": {V1: v1Hash},
		} {
			magnet, _ := url.Parse(raw)
			if hashes, err := MagnetURIInfoHashes(magnet); err != nil || hashes != want {
				t.Errorf("MagnetURIInfoHashes(%s) = %+v, %v; want %+v", raw, hashes, err, want)
			}
		}
		for _, raw := range []string{"magnet:?dn=no-hash", "magnet:?xt=urn:BTIH:" + v1Hash, "magnet:?xt=urn:btih:" + v1Hash[:39] + "x",
			"magnet:?xt=urn:btih:" + v1Hash + "&xt=urn:btih:" + strings.Repeat("0", 40), "magnet:?xt=urn:btmh:1220" + v1Hash, "http://example.com/a.torrent",
			// a padded base32 hash: 32 characters, 19 bytes (libtorrent requires 20: magnet_uri.cpp, parse_magnet_uri)
			"magnet:?xt=urn:btih:" + v1Base32[:31] + "=",
			// B3: a multihash of another function than SHA-256 fails the whole URI on libtorrent 2, a valid btih too
			"magnet:?xt=urn:btmh:1114" + v2Hash, "magnet:?xt=urn:btih:" + v1Hash + "&xt=urn:btmh:1114" + v2Hash,
			// the text libtorrent parses: the fragment ends the last value, a name runs to the next "=", a ".x.y"
			// suffix is not stripped, the URI starts with "magnet:?", the escapes are valid
			"magnet:?xt=urn:btih:" + v1Hash + "#fragment", "magnet:?a&xt=urn:btih:" + v1Hash, "magnet:?xt.1.2=urn:btih:" + v1Hash,
			"magnet://host?xt=urn:btih:" + v1Hash, "magnet:?xt=urn:btih:%zz" + v1Hash} {
			magnet, _ := url.Parse(raw)
			if hashes, err := MagnetURIInfoHashes(magnet); err == nil {
				t.Errorf("MagnetURIInfoHashes(%s) = %+v, expected an error", raw, hashes)
			}
		}
		if _, err := MagnetURIInfoHashes(nil); err == nil {
			t.Error("MagnetURIInfoHashes(nil): expected an error")
		}
		metadata := TorrentMetadata{InfoHashV1: v1Hash, InfoHashV2: v2Hash, Info: &TorrentMetadataInfo{Name: "a b"}}
		if hashes, err := MagnetURIInfoHashes(metadata.MagnetURI()); err != nil || hashes != (InfoHashes{V1: v1Hash, V2: v2Hash}) {
			t.Errorf("hashes of TorrentMetadata.MagnetURI: %+v, %v", hashes, err)
		}
		if id := (InfoHashes{V1: v1Hash, V2: v2Hash}).TorrentID(); id != v2Hash[:40] {
			t.Errorf("TorrentID of a hybrid torrent: %s", id)
		}
		if id := (InfoHashes{V1: v1Hash}).TorrentID(); id != v1Hash {
			t.Errorf("TorrentID of a v1 torrent: %s", id)
		}
		// .torrent files: the hashes of the raw info dictionary (expected values computed with Python hashlib
		// over the same info dictionaries)
		bencoded := func(s string) string { return strconv.Itoa(len(s)) + ":" + s }
		const pieces, pieceRoot = "ABCDEFGHIJKLMNOPQRST", "0123456789abcdef0123456789abcdef"
		fileTree := bencoded("file tree") + "d" + bencoded("file.bin") + "d" + bencoded("") + "d" + bencoded("length") + "i5e" + bencoded("pieces root") + bencoded(pieceRoot) + "eee"
		infos := map[string]struct {
			info string
			want InfoHashes
		}{
			"v1 single file": {"d" + bencoded("length") + "i12345e" + bencoded("name") + bencoded("file.bin") + bencoded("piece length") + "i16384e" + bencoded("pieces") + bencoded(pieces) + "e",
				InfoHashes{V1: "16e2978e0de48c198f492498c7b0f22b06c81038"}},
			"v1 files": {"d" + bencoded("files") + "ld" + bencoded("length") + "i1e" + bencoded("path") + "l" + bencoded("a") + "eed" + bencoded("length") + "i2e" + bencoded("path") + "l" + bencoded("b") + "eee" +
				bencoded("name") + bencoded("dir") + bencoded("piece length") + "i16384e" + bencoded("pieces") + bencoded(pieces) + "e", InfoHashes{V1: "782c9bb2199924996d0f45b506ed4af72ad71c5f"}},
			"v2 only": {"d" + fileTree + bencoded("meta version") + "i2e" + bencoded("name") + bencoded("file.bin") + bencoded("piece length") + "i16384ee",
				InfoHashes{V2: "6e73949139d14ca8b3254627a349172d4a1442b7d735239417098ba0474b5637"}},
			"hybrid": {"d" + fileTree + bencoded("length") + "i5e" + bencoded("meta version") + "i2e" + bencoded("name") + bencoded("file.bin") + bencoded("piece length") + "i16384e" + bencoded("pieces") + bencoded(pieces) + "e",
				InfoHashes{V1: "6dea8824832e9bb4778ad9cebcbd7cc416ead7db", V2: v2Hash}},
		}
		for name, tc := range infos {
			// around the info dictionary: keys before and after it, nested values, trailing bytes
			torrent := "d" + bencoded("announce") + bencoded("http://tracker.example/announce") + bencoded("announce-list") + "ll" + bencoded("http://a.example") + "ee" +
				bencoded("creation date") + "i1700000000e" + bencoded("info") + tc.info + bencoded("url-list") + "l" + bencoded("http://seed.example/") + "ee\n"
			if hashes, err := TorrentFileInfoHashes([]byte(torrent)); err != nil || hashes != tc.want {
				t.Errorf("%s: TorrentFileInfoHashes = %+v, %v; want %+v", name, hashes, err, tc.want)
			}
		}
		// a "meta version" that is not an integer is version 1 (as libtorrent reads it)
		oddVersion := "d" + fileTree + bencoded("meta version") + bencoded("2") + bencoded("name") + bencoded("file.bin") + "e"
		v1Sum := sha1.Sum([]byte(oddVersion))
		if hashes, err := TorrentFileInfoHashes([]byte("d" + bencoded("info") + oddVersion + "e")); err != nil || hashes != (InfoHashes{V1: hex.EncodeToString(v1Sum[:])}) {
			t.Errorf("meta version string: %+v, %v", hashes, err)
		}
		// two info keys (not canonical): the first one is the info dictionary, as libtorrent finds it
		// (bdecode.cpp, bdecode_node::dict_find: the first matching key; torrent_info.cpp, dict_find_dict("info"))
		if hashes, err := TorrentFileInfoHashes([]byte("d" + bencoded("info") + infos["v1 files"].info + bencoded("info") + infos["v1 single file"].info + "e")); err != nil ||
			hashes != infos["v1 files"].want {
			t.Errorf("two info keys: %+v, %v; want the hashes of the first one %+v", hashes, err, infos["v1 files"].want)
		}
		if hashes, err := TorrentFileInfoHashes([]byte("d" + bencoded("info") + "i1e" + bencoded("info") + infos["v1 files"].info + "e")); err == nil {
			t.Errorf("first info key not a dictionary: %+v, expected an error (libtorrent ignores the next ones)", hashes)
		}
		for name, invalid := range map[string]string{
			"empty":               "",
			"list":                "l" + bencoded("info") + "e",
			"no info":             "d" + bencoded("name") + bencoded("x") + "e",
			"info not a dict":     "d" + bencoded("info") + "i1ee",
			"truncated":           "d" + bencoded("info") + "d" + bencoded("name"),
			"string too long":     "d" + bencoded("info") + "d4:name99:xee",
			"key not a string":    "d" + bencoded("info") + "di1ei2eee",
			"bad integer":         "d" + bencoded("info") + "d" + bencoded("length") + "i1x2eee",
			"unknown value":       "d" + bencoded("info") + "d" + bencoded("length") + "x1eee",
			"meta version 3":      "d" + bencoded("info") + "d" + bencoded("meta version") + "i3eee",
			"too deep":            "d" + bencoded("info") + "d" + bencoded("a") + strings.Repeat("l", 101) + strings.Repeat("e", 101) + "ee",
			"top level truncated": "d" + bencoded("info"),
		} {
			if hashes, err := TorrentFileInfoHashes([]byte(invalid)); err == nil {
				t.Errorf("%s: TorrentFileInfoHashes = %+v, expected an error", name, hashes)
			}
		}
	})

	t.Run("rss_articles_lenient", func(t *testing.T) {
		// captured from qBittorrent v5.3.1 /api/v2/rss/items?withData=true (v5.0.0 sends the same) for a local feed
		// whose second item carries an <isRead>yes</isRead> element: the server keeps it as text under its local
		// name, it used to fail the whole decoding
		const captured = `{"review":{"articles":[{"creator":"someone","date":"25 Nov 2026 09:00:00 +0000","id":"a1","link":"http://127.0.0.1:8099/a1","title":"Normal article S01E01","torrentURL":"http://127.0.0.1:8099/a1"},{"date":"25 Nov 2026 11:00:00 +0000","id":"a2","isRead":"yes","link":"http://127.0.0.1:8099/a2","title":"Article with an isRead element","torrentURL":"http://127.0.0.1:8099/a2"}],"hasError":false,"isLoading":false,"lastBuildDate":"","title":"review feed","uid":"{13a3b9a7-479e-4f2a-b08c-b1f051d1157f}","url":"http://127.0.0.1:8099/evil.xml"}}`
		var root RSSFolder
		if err := json.Unmarshal([]byte(captured), &root); err != nil {
			t.Fatalf("decoding the captured RSS tree: %v", err)
		}
		feed := root["review"].Feed
		if feed == nil || len(feed.Articles) != 2 {
			t.Fatalf("captured RSS tree: %+v", root)
		}
		first, second := feed.Articles[0], feed.Articles[1]
		if first.ID != "a1" || first.IsRead || first.Extra["creator"] != "someone" || !first.Date.Equal(time.Date(2026, time.November, 25, 9, 0, 0, 0, time.UTC)) ||
			second.ID != "a2" || !second.IsRead || second.Extra != nil || second.Title != "Article with an isRead element" {
			t.Errorf("captured articles: %+v / %+v", first, second)
		}
		// encoded back as sent, the isRead text written as the boolean the server reads it as
		var sent map[string]any
		_ = json.Unmarshal([]byte(captured), &sent)
		sent["review"].(map[string]any)["articles"].([]any)[1].(map[string]any)["isRead"] = true
		if encoded := encodedKeys(t, root); !reflect.DeepEqual(encoded, sent) {
			t.Errorf("captured RSS tree not encoded back as sent:\n got %v\nwant %v", encoded, sent)
		}
		// derived from it: the other isRead texts and values (read as QVariant::toBool does), and known keys of
		// unexpected types (kept as text in Extra, written back in place of the zero fields)
		const payload = `{"feed":{"uid":"{00000000-0000-0000-0000-000000000004}","url":"http://127.0.0.1:8099/feed.xml","isLoading":false,"hasError":false,"title":"t","lastBuildDate":"","articles":[` +
			`{"id":"b","isRead":"0"},{"id":"c","isRead":"FALSE"},{"id":"d","isRead":""},{"id":"e","isRead":" false "},{"id":"f","isRead":true},{"id":"g","isRead":1},{"id":"h","isRead":0},{"id":"i","isRead":null},` +
			`{"id":7,"date":"not a date","title":["x"],"isRead":{"k":1},"torrentURL":null,"creator":"c","rank":1700000000}]}}`
		root = nil
		if err := json.Unmarshal([]byte(payload), &root); err != nil {
			t.Fatalf("decoding RSS tree: %v", err)
		}
		articles := root["feed"].Feed.Articles
		read := make(map[string]bool, len(articles))
		for _, article := range articles {
			read[article.ID] = article.IsRead
		}
		if want := map[string]bool{"b": false, "c": false, "d": false, "e": true, "f": true, "g": true, "h": false, "i": false, "": false}; !reflect.DeepEqual(read, want) {
			t.Errorf("isRead decoded as %v, want %v", read, want)
		}
		odd := articles[len(articles)-1]
		if wantExtra := map[string]string{"id": "7", "date": "not a date", "title": `["x"]`, "isRead": `{"k":1}`, "creator": "c", "rank": "1700000000"}; !reflect.DeepEqual(odd.Extra, wantExtra) ||
			odd.ID != "" || !odd.Date.IsZero() || odd.Title != "" || odd.IsRead || odd.TorrentURL != "" {
			t.Errorf("article with unexpected values: %+v", odd)
		}
		if raw := encodedKeys(t, odd); raw["id"] != "7" || raw["date"] != "not a date" || raw["title"] != `["x"]` || raw["isRead"] != `{"k":1}` || raw["creator"] != "c" || raw["torrentURL"] != "" {
			t.Errorf("article with unexpected values encoded as %v", raw)
		}
	})
	t.Run("fixture_torrents", func(t *testing.T) {
		// the committed .torrent files of the fixtures (testdata/fixtures.py) have the hashes the tests use, and
		// fixtureContent gives the bytes their pieces hash (the content the seeder of the setup seeds)
		for _, fixture := range fixtureTorrents {
			data := fixture.data(t)
			if hashes, err := TorrentFileInfoHashes(data); err != nil || hashes != (InfoHashes{V1: fixture.hash}) || bencodeInfoHash(t, data) != fixture.hash {
				t.Errorf("%s: info hashes %+v (%v), want %s", fixture.name, hashes, err, fixture.hash)
			}
			meta := fixture.metainfo(t)
			var content []byte
			for _, file := range meta.files {
				content = append(content, fixtureContent(file.path, file.size)...)
			}
			var pieces [][]byte
			for start := 0; start < len(content); start += meta.pieceLength {
				sum := sha1.Sum(content[start:min(start+meta.pieceLength, len(content))])
				pieces = append(pieces, sum[:])
			}
			if meta.name != fixture.name || meta.pieceLength != 16384 || len(meta.pieces) == 0 || !reflect.DeepEqual(pieces, meta.pieces) {
				t.Errorf("%s: %d pieces of %d bytes, the content gives %d other pieces", fixture.name, len(meta.pieces), meta.pieceLength, len(pieces))
			}
			if len(meta.trackers) == 0 || meta.trackers[0][0] != fixtureTrackerURL || meta.comment == "" || meta.createdBy == "" || meta.creationDate == 0 {
				t.Errorf("%s: trackers %v, comment %q, created by %q at %d", fixture.name, meta.trackers, meta.comment, meta.createdBy, meta.creationDate)
			}
		}
		if _, err := decodeBencode([]byte("d1:bi1e1:ai2ee")); err == nil {
			t.Error("decodeBencode accepted unsorted keys")
		}
		for _, invalid := range []string{"i01e", "i-0e", "01:a", "d1:a", "l", "i1ex"} {
			if _, err := decodeBencode([]byte(invalid)); err == nil {
				t.Errorf("decodeBencode accepted %q", invalid)
			}
		}
	})

	t.Run("login_answered_by_a_proxy_403_page", func(t *testing.T) {
		// E1 (round 8): a login is sent without automatic login (autoAuth false): a 403 page answered to it (a WAF, a
		// proxy refusing the client) is returned, it must not start a nested login on the held loginLock (a deadlock
		// until ctx ends)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(contentTypeHeader, "text/html")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "<html><body>403 Forbidden</body></html>")
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, PasswordAuth("admin", "pa55"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		start := time.Now()
		if err = c.Login(ctx); !isHTTPStatus(err, http.StatusForbidden) || errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Login answered by a 403 page: %v, want the 403 HTTPError", err)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("Login took %v: waited for its own lock", elapsed)
		}
	})

	t.Run("ended_sessions_bounded", func(t *testing.T) {
		// E2 (round 8): endedSessions keeps the last endedSessionsKept sessions: the oldest is forgotten, the memory is
		// bounded
		var es endedSessions
		for i := range endedSessionsKept + 1 {
			es.add("SID", string(rune('a'+i)))
		}
		if len(es.cookies) != endedSessionsKept {
			t.Errorf("%d sessions kept, want %d", len(es.cookies), endedSessionsKept)
		}
		if es.has("SID", "a") {
			t.Error("the oldest ended session is still kept")
		}
		for i := 1; i <= endedSessionsKept; i++ {
			if !es.has("SID", string(rune('a'+i))) {
				t.Errorf("ended session %d forgotten", i)
			}
		}
		if es.has("QBT_SID_1", "b") {
			t.Error("a cookie of another name matched an ended session")
		}
	})

	t.Run("relogin_ends_only_session_cookies", func(t *testing.T) {
		// E3 (round 8): a cookie a reverse proxy changes on every answer (not a session cookie) is never "ended": one
		// auth/logout per replaced session, carrying the session cookie
		var (
			lock    sync.Mutex
			logins  int
			answers int
			logouts []string
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			defer lock.Unlock()
			answers++
			http.SetCookie(w, &http.Cookie{Name: "rotating", Value: strings.Repeat("r", answers), Path: "/"})
			switch {
			case strings.HasSuffix(r.URL.Path, "/auth/login"):
				logins++
				sid := base64.StdEncoding.EncodeToString([]byte(strings.Repeat(string(rune('a'+logins)), 24)))
				http.SetCookie(w, &http.Cookie{Name: "SID", Value: sid, Path: "/"})
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "Ok.")
			case strings.HasSuffix(r.URL.Path, "/auth/logout"):
				logouts = append(logouts, r.Header.Get("Cookie"))
			default:
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "v5.3.1")
			}
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, PasswordAuth("admin", "pa55"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		for range 2 {
			if err = c.Login(ctx); err != nil {
				t.Fatalf("Login: %v", err)
			}
		}
		lock.Lock()
		defer lock.Unlock()
		if len(logouts) != 1 || !strings.Contains(logouts[0], "SID=") {
			t.Errorf("auth/logout requests %q, want one carrying the replaced SID", logouts)
		}
	})

	t.Run("session_id_shapes", func(t *testing.T) {
		// E4 (round 8): standard base64 of 24 bytes: every character class edge accepted, anything else refused
		for _, value := range []string{
			strings.Repeat("A", 32), strings.Repeat("Z", 32), strings.Repeat("a", 32), strings.Repeat("z", 32),
			strings.Repeat("0", 32), strings.Repeat("9", 32), strings.Repeat("+", 32), strings.Repeat("/", 32),
		} {
			if !isSessionID(value) {
				t.Errorf("isSessionID(%q) = false, want true", value)
			}
		}
		for _, value := range []string{
			strings.Repeat("A", 31), strings.Repeat("A", 33), strings.Repeat("-", 32), strings.Repeat("_", 32),
			strings.Repeat("=", 32), strings.Repeat("@", 32), strings.Repeat("[", 32), strings.Repeat("`", 32),
			strings.Repeat("{", 32), strings.Repeat(":", 32), strings.Repeat(".", 32),
		} {
			if isSessionID(value) {
				t.Errorf("isSessionID(%q) = true, want false", value)
			}
		}
	})

	t.Run("empty_body_with_an_invalid_content_type", func(t *testing.T) {
		// E5 (round 8): mime.ParseMediaType returns "text/plain" with ErrInvalidMediaParameter for "text/plain; charset":
		// an empty answer with it is not an answer of the API (the server always sends a valid Content-Type)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header()["Content-Type"] = []string{"text/plain; charset"}
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if version, err := c.GetApplicationVersion(context.Background()); err == nil || !strings.Contains(err.Error(), "/api/v2/app/version") {
			t.Errorf("empty answer with an invalid Content-Type: %q, %v (want an error naming the request path)", version, err)
		}
	})

	t.Run("double_decoding_of_a_0x80_byte", func(t *testing.T) {
		// E6 (round 8): "À" is C3 80 in UTF-8: its 0x80 byte must be escaped too
		const sample = "http://t.example.com/À"
		if escaped := escapeURLForDoubleDecoding(sample); serverSecondDecoding(escaped) != sample {
			t.Errorf("escapeURLForDoubleDecoding(%q) = %q: the server would get %q", sample, escaped, serverSecondDecoding(escaped))
		}
	})

	t.Run("web_seed_with_a_del_character", func(t *testing.T) {
		// E6 (round 8): the server sends the URL of a web seed as it is: a DEL character (a control for net/url) is escaped
		var seed TorrentWebSeed
		if err := json.Unmarshal([]byte(`{"url":"http://s.example.com/a\u007fb"}`), &seed); err != nil || seed.URL == nil || seed.URL.Path != "/a\x7fb" {
			t.Errorf("web seed with a DEL: %+v, %v", seed, err)
		}
	})

	t.Run("post_replayed_with_its_form_after_a_login", func(t *testing.T) {
		// E7 (round 8): the request that got the 403 of a missing session is replayed after the login with its whole body
		var (
			lock  sync.Mutex
			forms []string
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/auth/login") {
				http.SetCookie(w, &http.Cookie{Name: "SID", Value: strings.Repeat("s", 32), Path: "/"})
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "Ok.")
				return
			}
			if _, err := r.Cookie("SID"); err != nil {
				writeServerError(w, http.StatusForbidden, "")
				return
			}
			_ = r.ParseForm()
			lock.Lock()
			forms = append(forms, r.PostForm.Get("tags"))
			lock.Unlock()
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, PasswordAuth("admin", "pa55"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err = c.CreateTags(context.Background(), []string{"a", "b"}); err != nil {
			t.Fatalf("CreateTags: %v", err)
		}
		lock.Lock()
		defer lock.Unlock()
		if len(forms) != 1 || forms[0] != "a,b" {
			t.Errorf("replayed forms %q, want [a,b]", forms)
		}
	})

	t.Run("every_api_request_logs_in_automatically", func(t *testing.T) {
		// E1 (round 8): every requestExecute call asks for the automatic login (autoAuth true) but the ones of the session
		// lifecycle (the login itself, Logout)
		allowed := map[string]bool{"loginLocked": true, "Logout": true}
		files, _ := filepath.Glob("*.go")
		fset := token.NewFileSet()
		calls := 0
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			src, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			file, err := parser.ParseFile(fset, name, src, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range file.Decls {
				function, ok := decl.(*ast.FuncDecl)
				if !ok || function.Body == nil {
					continue
				}
				ast.Inspect(function.Body, func(node ast.Node) bool {
					call, ok := node.(*ast.CallExpr)
					if !ok {
						return true
					}
					selector, ok := call.Fun.(*ast.SelectorExpr)
					if !ok || selector.Sel.Name != "requestExecute" || len(call.Args) != 3 {
						return true
					}
					calls++
					autoAuth, _ := call.Args[2].(*ast.Ident)
					if want := !allowed[function.Name.Name]; autoAuth == nil || (autoAuth.Name == "true") != want {
						t.Errorf("%s: %s calls requestExecute with autoAuth %s, want %v", fset.Position(call.Pos()), function.Name.Name,
							src[fset.Position(call.Args[2].Pos()).Offset:fset.Position(call.Args[2].End()).Offset], want)
					}
					return true
				})
			}
		}
		if calls < 100 {
			t.Errorf("only %d requestExecute calls found", calls)
		}
	})

	t.Run("more_values_refused_before_sending", func(t *testing.T) {
		// E7, E8, E9 (round 8): values the server would misread, refused without any request; their edges accepted
		var requests int
		var lock sync.Mutex
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			requests++
			lock.Unlock()
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			_, _ = io.WriteString(w, "Ok.")
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		magnet, _ := url.Parse("magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567")
		magnetHost, _ := url.Parse("magnet://host?xt=urn:btih:0123456789abcdef0123456789abcdef01234567")
		magnetPath, _ := url.Parse("magnet:/path?xt=urn:btih:0123456789abcdef0123456789abcdef01234567")
		file := map[string][]byte{"a.torrent": []byte("d4:infod4:name1:aee")}
		priorities := &AddNewTorrentsOptions{FilePriorities: []FilePriority{FilePriorityNormal}}
		tooFast := SpeedFromBytes(math.MaxInt32 + 1)
		for name, call := range map[string]func() error{
			"New nil endpoint": func() error { _, err := New(nil, NoAuth()); return err },
			"AddNewTorrents nil URL": func() error {
				_, err := c.AddNewTorrents(ctx, nil, []*url.URL{nil}, nil)
				return err
			},
			"AddNewTorrents magnet with a host": func() error {
				_, err := c.AddNewTorrents(ctx, nil, []*url.URL{magnetHost}, nil)
				return err
			},
			"AddNewTorrents magnet with a path": func() error {
				_, err := c.AddNewTorrents(ctx, nil, []*url.URL{magnetPath}, nil)
				return err
			},
			"AddNewTorrents FilePriorities with a file": func() error {
				_, err := c.AddNewTorrents(ctx, file, nil, priorities)
				return err
			},
			"AddNewTorrents FilePriorities with a file and a URL": func() error {
				_, err := c.AddNewTorrents(ctx, file, []*url.URL{magnet}, priorities)
				return err
			},
			"AddNewTorrents FilePriorities with two URLs": func() error {
				_, err := c.AddNewTorrents(ctx, nil, []*url.URL{magnet, magnet}, priorities)
				return err
			},
			"SetRSSAutoDownloadingRule speed limit": func() error {
				return c.SetRSSAutoDownloadingRule(ctx, "r", RSSAutoDownloadingRule{TorrentParams: &RSSTorrentParams{UploadSpeedLimit: &tooFast}})
			},
			"AddRSSFeed empty URL":                 func() error { return c.AddRSSFeed(ctx, "", nil) },
			"SetRSSFeedRefreshInterval empty path": func() error { return c.SetRSSFeedRefreshInterval(ctx, "", time.Minute) },
			// E5, E8 (round 9)
			"SetRSSAutoDownloadingRule private key as SSLCertificate": func() error {
				key := "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"
				return c.SetRSSAutoDownloadingRule(ctx, "r", RSSAutoDownloadingRule{TorrentParams: &RSSTorrentParams{SSLCertificate: &key}})
			},
			"ImportRSSAutoDownloadingRules invalid JSON": func() error { return c.ImportRSSAutoDownloadingRules(ctx, []byte("{")) },
			"CreateCategory empty name":                  func() error { return c.CreateCategory(ctx, "", nil) },
			"AddTorrentWebSeeds no URL": func() error {
				return c.AddTorrentWebSeeds(ctx, "0123456789abcdef0123456789abcdef01234567", nil)
			},
			"RemoveTorrentWebSeeds no URL": func() error {
				return c.RemoveTorrentWebSeeds(ctx, "0123456789abcdef0123456789abcdef01234567", []*url.URL{})
			},
		} {
			if err := call(); err == nil {
				t.Errorf("%s: expected an error", name)
			}
		}
		lock.Lock()
		if requests != 0 {
			t.Errorf("%d requests sent for refused values, want none", requests)
		}
		lock.Unlock()
		// the edges stay accepted
		for name, call := range map[string]func() error{
			"AddNewTorrents options with two URLs": func() error {
				_, err := c.AddNewTorrents(ctx, nil, []*url.URL{magnet, magnet}, &AddNewTorrentsOptions{Stopped: Bool(true)})
				return err
			},
			"AddNewTorrents options with a file": func() error {
				_, err := c.AddNewTorrents(ctx, file, nil, &AddNewTorrentsOptions{Stopped: Bool(true)})
				return err
			},
			"AddRSSFeed nil options":              func() error { return c.AddRSSFeed(ctx, "http://feed/x", nil) },
			"AddRSSFeed options without interval": func() error { return c.AddRSSFeed(ctx, "http://feed/x", &AddRSSFeedOptions{Path: String("p")}) },
			"AddRSSFeed global interval": func() error {
				return c.AddRSSFeed(ctx, "http://feed/x", &AddRSSFeedOptions{RefreshInterval: Duration(0)})
			},
			"ShareLimits ratio 0": func() error { return c.SetTorrentShareLimits(ctx, []string{"h"}, ShareLimits{RatioLimit: Float64(0)}) },
		} {
			if err := call(); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
		// E5 (round 9): a SeedMode set alone is sent in both keys on a copy: the rule of the caller is unchanged
		alone := &RSSTorrentParams{SeedMode: Bool(true)}
		if err := c.SetRSSAutoDownloadingRule(ctx, "r", RSSAutoDownloadingRule{TorrentParams: alone}); err != nil || alone.SkipChecking != nil {
			t.Errorf("SetRSSAutoDownloadingRule SeedMode alone: %v, the TorrentParams of the caller changed: SkipChecking %v", err, alone.SkipChecking)
		}
	})

	t.Run("rarely_called_paths", func(t *testing.T) {
		// E9 (round 8): calls no other test makes (Shutdown would stop a live server), and values refused before sending
		var (
			lock     sync.Mutex
			requests []string
			answer   = "Ok."
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			requests = append(requests, strings.TrimPrefix(r.URL.Path, "/api/v2/"))
			body := answer
			lock.Unlock()
			if strings.HasSuffix(r.URL.Path, "/search/status") || strings.HasSuffix(r.URL.Path, "/log/peers") {
				w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
				_, _ = io.WriteString(w, "[]")
				return
			}
			if strings.HasSuffix(r.URL.Path, "/torrentcreator/addTask") {
				w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
				_, _ = io.WriteString(w, `{"taskID":"t1"}`)
				return
			}
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			_, _ = io.WriteString(w, body)
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		// Shutdown is never called by the live suite (it would stop the server)
		if err = c.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
		// a server answering no job: an error, not a panic
		if _, err = c.GetSearchStatus(ctx, 1); err == nil {
			t.Error("GetSearchStatus answered no job: expected an error")
		}
		// every tier empty: no tracker, no panic
		if _, err = c.AddTorrentCreatorTask(ctx, TorrentCreatorTaskOptions{SourcePath: "/src", Trackers: [][]string{{}}}); err != nil {
			t.Errorf("AddTorrentCreatorTask with an empty tier: %v", err)
		}
		// PeerLogFilters without LastKnownID
		if _, err = c.GetPeerLog(ctx, &PeerLogFilters{}); err != nil {
			t.Errorf("GetPeerLog with empty filters: %v", err)
		}
		// the description of a Client, whatever the verb
		if printed := fmt.Sprintf("%v", c); !strings.HasPrefix(printed, "qbtapi.Client{URL: "+server.URL) {
			t.Errorf("%%v of a Client: %q", printed)
		}
		lock.Lock()
		requests = nil
		lock.Unlock()
		tooFast := SpeedFromBytes(math.MaxInt32 + 1)
		magnet, _ := url.Parse("magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567")
		for name, call := range map[string]func() error{
			"GetSearchStatus 0":                 func() error { _, err := c.GetSearchStatus(ctx, 0); return err },
			"FetchTorrentMetadata blank source": func() error { _, err := c.FetchTorrentMetadata(ctx, " ", ""); return err },
			"SetRSSFeedURL empty path":          func() error { return c.SetRSSFeedURL(ctx, "", "http://feed/x") },
			"SetRSSFeedURL empty URL":           func() error { return c.SetRSSFeedURL(ctx, "feed", "") },
			"AddNewTorrents DownloadSpeedLimit": func() error {
				_, err := c.AddNewTorrents(ctx, nil, []*url.URL{magnet}, &AddNewTorrentsOptions{DownloadSpeedLimit: &tooFast})
				return err
			},
		} {
			if err := call(); err == nil {
				t.Errorf("%s: expected an error", name)
			}
		}
		lock.Lock()
		defer lock.Unlock()
		if len(requests) != 0 {
			t.Errorf("requests sent for refused values: %q", requests)
		}
	})

	t.Run("add_error_other_than_409", func(t *testing.T) {
		// E7 (round 8): only the 409 of torrents/add is ErrTorrentsNotAdded: a 400 (e.g. FilePriorities not matching the
		// files on qBittorrent 5.3) is a plain HTTPError
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeServerError(w, http.StatusBadRequest, "Length of filePriorities must equal number of files in torrent")
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		magnet, _ := url.Parse("magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567")
		if _, err = c.AddNewTorrents(context.Background(), nil, []*url.URL{magnet}, nil); errors.Is(err, ErrTorrentsNotAdded) || !isHTTPStatus(err, http.StatusBadRequest) {
			t.Errorf("torrents/add answered 400: %v, want a plain 400 HTTPError", err)
		}
	})

	t.Run("feed_without_articles_encoded_as_sent", func(t *testing.T) {
		// E8 (round 8): a feed with data and no article: the server sends "articles":[] (RSS::Feed::toJsonObject), never null
		encoded, err := json.Marshal(RSSFeed{HasData: true})
		if err != nil || !strings.Contains(string(encoded), `"articles":[]`) {
			t.Errorf("RSSFeed with data and no article: %s (%v)", encoded, err)
		}
	})
	t.Run("parameter_golden_tables", func(t *testing.T) {
		// the exact form of each option struct, as sent by the public method taking it (captured by a fake
		// server). The wire keys are the ones the server reads: qBittorrent 5.3.1 sources unless noted,
		// src/webui/api/<controller>.cpp:<line> (src/base/... for the keys of the JSON payloads).
		type captured struct {
			method string // API method (e.g. "torrents/info")
			form   url.Values
		}
		var (
			lock     sync.Mutex
			requests []captured
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.Header.Get(contentTypeHeader), "multipart/form-data") {
				if err := r.ParseMultipartForm(1 << 20); err != nil {
					t.Errorf("parsing the multipart form: %v", err)
				}
			} else if err := r.ParseForm(); err != nil {
				t.Errorf("parsing the form: %v", err)
			}
			form := url.Values{}
			for key, values := range r.Form {
				form[key] = values
			}
			method := strings.TrimPrefix(r.URL.Path, "/"+apiPrefix+"/")
			lock.Lock()
			requests = append(requests, captured{method, form})
			lock.Unlock()
			switch method {
			case "torrents/info", "log/main", "log/peers":
				w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
				_, _ = io.WriteString(w, "[]")
			case "torrentcreator/addTask":
				w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
				_, _ = io.WriteString(w, `{"taskID":"t1"}`)
			case "search/start":
				w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
				_, _ = io.WriteString(w, `{"id":1}`)
			case "search/results":
				w.Header().Set(contentTypeHeader, contentTypeHeaderJSON)
				_, _ = io.WriteString(w, `{"results":[],"status":"Stopped","total":0}`)
			default:
				w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
				_, _ = io.WriteString(w, "Ok.")
			}
		}))
		defer server.Close()
		endpoint, _ := url.Parse(server.URL)
		c, err := New(endpoint, NoAuth())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		magnet, _ := url.Parse("magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567")
		ssl := TorrentSSLParameters{
			Certificate: "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n",
			PrivateKey:  "-----BEGIN RSA PRIVATE KEY-----\nAAAA\n-----END RSA PRIVATE KEY-----\n",
			DHParams:    "-----BEGIN DH PARAMETERS-----\nAAAA\n-----END DH PARAMETERS-----\n",
		}
		kib := func(n int64) Speed { return SpeedFromBytes(n * 1024) }
		lastMatch := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.FixedZone("", 3600))
		type golden struct {
			name   string
			value  any // the option struct the case sets (for the coverage check), nil for none
			call   func() error
			method string
			want   url.Values
			json   map[string]string // form keys holding JSON: compared decoded, the value of want ignored
		}
		cases := []golden{
			// torrents/info: torrentscontroller.cpp:667-677
			{name: "TorrentListFilters (every field)", value: TorrentListFilters{State: FilterStateStalledDownloading.Ptr(), Category: String("c a+b"),
				Tag: String("t&u"), Sort: TorrentSortKeyAddedOn.Ptr(), ReverseSort: Bool(true), Limit: Int(10), Offset: Int(-2),
				Hashes: []string{"h1", "h2"}, Private: Bool(false), IncludeFiles: Bool(true), IncludeTrackers: Bool(false)},
				method: "torrents/info", want: url.Values{"filter": {"stalled_downloading"}, "category": {"c a+b"}, "tag": {"t&u"},
					"sort": {"added_on"}, "reverse": {"true"}, "limit": {"10"}, "offset": {"-2"}, "hashes": {"h1|h2"}, "private": {"false"},
					"includeFiles": {"true"}, "includeTrackers": {"false"}}},
			{name: "TorrentListFilters (without category nor tag, not reversed)", value: TorrentListFilters{Category: String(""), Tag: String(""),
				ReverseSort: Bool(false), Private: Bool(true)},
				method: "torrents/info", want: url.Values{"category": {""}, "tag": {""}, "reverse": {"false"}, "private": {"true"}}},
			// torrents/add: torrentscontroller.cpp:1141-1195 and 1230-1232 (ssl_*); skip_checking: 5.2.4
			// torrentscontroller.cpp:1076 (seedMode replaces it in 5.3: :1143)
			{name: "AddNewTorrentsOptions (every field)", value: AddNewTorrentsOptions{SavePath: String("/s"), DownloadPath: String("/d"),
				UseDownloadPath: Bool(true), Category: String("cat"), Tags: []string{"a", "b c"}, SkipChecking: Bool(true), Stopped: Bool(true),
				AddToTopOfQueue: Bool(false), StopCondition: StopConditionMetadataReceived.Ptr(), ContentLayout: ContentLayoutSubfolder.Ptr(),
				Rename: String("new name"), UploadSpeedLimit: kib(1).Ptr(), DownloadSpeedLimit: UnlimitedSpeedLimit().Ptr(), RatioLimit: Float64(1.5),
				SeedingTimeLimit: Duration(90 * time.Minute), InactiveSeedingTimeLimit: Duration(NoSeedingTimeLimit),
				ShareLimitAction: ShareLimitActionRemove.Ptr(), ShareLimitsMode: ShareLimitsModeMatchAny.Ptr(), AutoTMM: Bool(false),
				SequentialDownload: Bool(true), FirstLastPiecePriority: Bool(true), ForceStart: Bool(false),
				FilePriorities: []FilePriority{FilePriorityMaximum, FilePriorityIgnored, FilePriorityHigh}, Downloader: String("plugin"),
				SSLParameters: &ssl},
				method: "torrents/add", want: url.Values{"urls": {magnet.String()}, "savepath": {"/s"}, "downloadPath": {"/d"},
					"useDownloadPath": {"true"}, "category": {"cat"}, "tags": {"a,b c"}, "skip_checking": {"true"}, "seedMode": {"true"},
					"stopped": {"true"}, "addToTopOfQueue": {"false"}, "stopCondition": {"MetadataReceived"}, "contentLayout": {"Subfolder"},
					"rename": {"new name"}, "upLimit": {"1024"}, "dlLimit": {"-1"}, "ratioLimit": {"1.5"}, "seedingTimeLimit": {"90"},
					"inactiveSeedingTimeLimit": {"-1"}, "shareLimitAction": {"Remove"}, "shareLimitsMode": {"MatchAny"}, "autoTMM": {"false"},
					"sequentialDownload": {"true"}, "firstLastPiecePrio": {"true"}, "forced": {"false"}, "filePriorities": {"7,0,6"},
					"downloader": {"plugin"}, "ssl_certificate": {ssl.Certificate}, "ssl_private_key": {ssl.PrivateKey}, "ssl_dh_params": {ssl.DHParams}}},
			{name: "AddNewTorrentsOptions (no limit as a zero speed, global share limits)", value: AddNewTorrentsOptions{UploadSpeedLimit: (&Speed{}),
				RatioLimit: Float64(GlobalRatioLimit), SeedingTimeLimit: Duration(GlobalSeedingTimeLimit)},
				method: "torrents/add", want: url.Values{"urls": {magnet.String()}, "upLimit": {"-1"}, "ratioLimit": {"-2"}, "seedingTimeLimit": {"-2"}}},
			// log/main: logcontroller.cpp:64-70, log/peers: logcontroller.cpp:110
			{name: "LogFilters", value: LogFilters{Normal: Bool(true), Info: Bool(false), Warning: Bool(true), Critical: Bool(false), LastKnownID: Int(42)},
				method: "log/main", want: url.Values{"normal": {"true"}, "info": {"false"}, "warning": {"true"}, "critical": {"false"}, "last_known_id": {"42"}}},
			{name: "PeerLogFilters", value: PeerLogFilters{LastKnownID: Int(7)}, method: "log/peers", want: url.Values{"last_known_id": {"7"}}},
			// torrentcreator/addTask: torrentcreatorcontroller.cpp:45-63 and 152 (startSeeding)
			{name: "TorrentCreatorTaskOptions", value: TorrentCreatorTaskOptions{SourcePath: "/src", TorrentFilePath: String("/out.torrent"),
				PieceSize: Bits(cunits.ImportInBytes(65536)), Private: Bool(true), StartSeeding: Bool(false), Comment: String("a comment"),
				Source: String("a source"), Trackers: [][]string{{"http://a/announce"}, {}, {"http://b/announce", "http://c/x|y"}},
				WebSeeds: []string{"http://s/1", "http://s/a b"}, Format: TorrentFormatV2.Ptr(), OptimizeAlignment: Bool(true),
				PaddedFileSizeLimit: Int(-1), IgnoreDotfiles: Bool(false)},
				method: "torrentcreator/addTask", want: url.Values{"sourcePath": {"/src"}, "torrentFilePath": {"/out.torrent"}, "pieceSize": {"65536"},
					"private": {"true"}, "startSeeding": {"false"}, "comment": {"a comment"}, "source": {"a source"},
					"trackers": {"http://a/announce|||http://b/announce|http://c/x%7Cy"}, "urlSeeds": {"http://s/1|http://s/a%20b"},
					"format": {"v2"}, "optimizeAlignment": {"true"}, "paddedFileSizeLimit": {"-1"}, "ignoreDotfiles": {"false"}}},
			// rss/addFeed: rsscontroller.cpp:62-66
			{name: "AddRSSFeedOptions", value: AddRSSFeedOptions{Path: String(`folder\feed`), RefreshInterval: Duration(90*time.Second + 500*time.Millisecond)},
				method: "rss/addFeed", want: url.Values{"url": {"http://feed/x"}, "path": {`folder\feed`}, "refreshInterval": {"90"}}},
			// torrents/setShareLimits: torrentscontroller.cpp:1629-1637
			{name: "ShareLimits (every field)", value: ShareLimits{RatioLimit: Float64(1.5), SeedingTimeLimit: Duration(90 * time.Minute),
				InactiveSeedingTimeLimit: Duration(NoSeedingTimeLimit), ShareLimitAction: ShareLimitActionStop.Ptr(), ShareLimitsMode: ShareLimitsModeMatchAll.Ptr()},
				method: "torrents/setShareLimits", want: url.Values{"hashes": {"h1|h2"}, "ratioLimit": {"1.5"}, "seedingTimeLimit": {"90"},
					"inactiveSeedingTimeLimit": {"-1"}, "shareLimitAction": {"Stop"}, "shareLimitsMode": {"MatchAll"}}},
			{name: "ShareLimits (zero value: the global limits)", value: ShareLimits{}, method: "torrents/setShareLimits",
				want: url.Values{"hashes": {"h1|h2"}, "ratioLimit": {"-2"}, "seedingTimeLimit": {"-2"}, "inactiveSeedingTimeLimit": {"-2"},
					"shareLimitAction": {"Default"}, "shareLimitsMode": {"Default"}}},
			// torrents/createCategory and editCategory: torrentscontroller.cpp:162-165 and 207-211
			{name: "CategoryOptions (every field)", value: CategoryOptions{SavePath: String("/s"), DownloadPath: &CategoryDownloadPath{Enabled: Bool(true), Path: "/d"},
				RatioLimit: Float64(2), SeedingTimeLimit: Duration(time.Hour), InactiveSeedingTimeLimit: Duration(GlobalSeedingTimeLimit),
				ShareLimitAction: ShareLimitActionEnableSuperSeeding.Ptr(), ShareLimitsMode: ShareLimitsModeMatchAny.Ptr()},
				method: "torrents/createCategory", want: url.Values{"category": {"cat"}, "savePath": {"/s"}, "downloadPathEnabled": {"true"},
					"downloadPath": {"/d"}, "ratioLimit": {"2"}, "seedingTimeLimit": {"60"}, "inactiveSeedingTimeLimit": {"-2"},
					"shareLimitAction": {"EnableSuperSeeding"}, "shareLimitsMode": {"MatchAny"}}},
			{name: "CategoryOptions (download path disabled)", value: CategoryOptions{DownloadPath: &CategoryDownloadPath{Enabled: Bool(false)}},
				method: "torrents/editCategory", want: url.Values{"category": {"cat"}, "downloadPathEnabled": {"false"}}},
			{name: "CategoryOptions (download path of the global setting)", value: CategoryOptions{DownloadPath: &CategoryDownloadPath{}},
				method: "torrents/editCategory", want: url.Values{"category": {"cat"}, "downloadPathEnabled": {""}}},
			// torrents/editTracker: torrentscontroller.cpp:1367-1372 (url, newUrl, tier); origUrl: 5.0.0 torrentscontroller.cpp:823-827
			{name: "TorrentTrackerEdit", value: TorrentTrackerEdit{NewURL: String("http://n/announce"), Tier: Int(3)}, method: "torrents/editTracker",
				want: url.Values{"hash": {"h"}, "origUrl": {"http://o/announce"}, "url": {"http://o/announce"}, "newUrl": {"http://n/announce"}, "tier": {"3"}}},
			// torrents/setSSLParameters: torrentscontroller.cpp:132-134 and 2249
			{name: "TorrentSSLParameters", value: ssl, method: "torrents/setSSLParameters",
				want: url.Values{"hash": {"h"}, "ssl_certificate": {ssl.Certificate}, "ssl_private_key": {ssl.PrivateKey}, "ssl_dh_params": {ssl.DHParams}}},
			// transfer/setSpeedLimits: transfercontroller.cpp:52-55 and 142
			{name: "SpeedLimits", value: SpeedLimits{UploadSpeedLimit: kib(100), DownloadSpeedLimit: UnlimitedSpeedLimit(), AlternativeUploadSpeedLimit: kib(30),
				AlternativeDownloadSpeedLimit: kib(40)}, method: "transfer/setSpeedLimits",
				want: url.Values{"up_limit": {"102400"}, "dl_limit": {"-1"}, "alt_up_limit": {"30720"}, "alt_dl_limit": {"40960"}}},
			// rss/setRule: rsscontroller.cpp:180-183; the rule keys: src/base/rss/rss_autodownloadrule.cpp:104-122, the torrent
			// params: src/base/bittorrent/addtorrentparams.cpp:38-59 (skip_checking: 5.2.4 addtorrentparams.cpp:47)
			{name: "RSSAutoDownloadingRule and RSSTorrentParams", value: RSSAutoDownloadingRule{Enabled: true, Priority: 2, MustContain: "a",
				MustNotContain: "b", UseRegex: true, EpisodeFilter: "1x1-;", SmartFilter: true, PreviouslyMatchedEpisodes: []string{"1x1"},
				AffectedFeeds: []string{"http://feed/x"}, IgnoreDays: 3, LastMatch: lastMatch,
				TorrentParams: &RSSTorrentParams{Category: String("cat"), Tags: []string{"t"}, SavePath: String("/s"), UseDownloadPath: Bool(true),
					DownloadPath: String("/d"), OperatingMode: TorrentOperatingModeForced.Ptr(), AddToTopOfQueue: Bool(true), Stopped: Bool(false),
					StopCondition: StopConditionFilesChecked.Ptr(), SkipChecking: Bool(true), SeedMode: Bool(true), ContentLayout: ContentLayoutOriginal.Ptr(),
					AutoTMM: Bool(false), UploadSpeedLimit: kib(1).Ptr(), DownloadSpeedLimit: (&Speed{}), RatioLimit: Float64(NoRatioLimit),
					SeedingTimeLimit: Duration(2 * time.Hour), InactiveSeedingTimeLimit: Duration(GlobalSeedingTimeLimit),
					ShareLimitAction: ShareLimitActionRemoveWithContent.Ptr(), ShareLimitsMode: ShareLimitsModeMatchAll.Ptr(),
					SSLCertificate: String(ssl.Certificate), SSLPrivateKey: String(ssl.PrivateKey), SSLDHParams: String(ssl.DHParams)}},
				method: "rss/setRule", want: url.Values{"ruleName": {"r"}, "ruleDef": nil}, json: map[string]string{"ruleDef": `{"enabled":true,
					"priority":2,"mustContain":"a","mustNotContain":"b","useRegex":true,"episodeFilter":"1x1-;","smartFilter":true,
					"previouslyMatchedEpisodes":["1x1"],"affectedFeeds":["http://feed/x"],"ignoreDays":3,"lastMatch":"04 Mar 2026 05:06:07 +0100",
					"torrentParams":{"category":"cat","tags":["t"],"save_path":"/s","use_download_path":true,"download_path":"/d",
					"operating_mode":"Forced","add_to_top_of_queue":true,"stopped":false,"stop_condition":"FilesChecked","skip_checking":true,
					"seed_mode":true,"content_layout":"Original","use_auto_tmm":false,"upload_limit":1024,"download_limit":-1,"ratio_limit":-1,
					"seeding_time_limit":120,"inactive_seeding_time_limit":-2,"share_limit_action":"RemoveWithContent","share_limits_mode":"MatchAll",
					"ssl_certificate":"-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n",
					"ssl_private_key":"-----BEGIN RSA PRIVATE KEY-----\nAAAA\n-----END RSA PRIVATE KEY-----\n",
					"ssl_dh_params":"-----BEGIN DH PARAMETERS-----\nAAAA\n-----END DH PARAMETERS-----\n"}}`}},
			// D1 (round 8): a SeedMode alone (a rule read from qBittorrent ≥ 5.3) is sent as skip_checking too, read by
			// qBittorrent ≤ 5.2 (and a SkipChecking alone as seed_mode); "" SSL parameters (sent back by the server) accepted
			{name: "RSSTorrentParams (SeedMode alone)", value: RSSAutoDownloadingRule{TorrentParams: &RSSTorrentParams{SeedMode: Bool(true),
				SSLCertificate: String(""), SSLPrivateKey: String(""), SSLDHParams: String("")}}, method: "rss/setRule",
				want: url.Values{"ruleName": {"r"}, "ruleDef": nil}, json: map[string]string{"ruleDef": `{"enabled":false,"priority":0,"mustContain":"",
					"mustNotContain":"","useRegex":false,"episodeFilter":"","smartFilter":false,"previouslyMatchedEpisodes":null,
					"affectedFeeds":null,"ignoreDays":0,"lastMatch":"","torrentParams":{"tags":null,"skip_checking":true,"seed_mode":true,
					"ssl_certificate":"","ssl_private_key":"","ssl_dh_params":""}}`}},
			{name: "RSSTorrentParams (SkipChecking alone)", value: RSSAutoDownloadingRule{TorrentParams: &RSSTorrentParams{SkipChecking: Bool(false)}},
				method: "rss/setRule", want: url.Values{"ruleName": {"r"}, "ruleDef": nil}, json: map[string]string{"ruleDef": `{"enabled":false,
					"priority":0,"mustContain":"","mustNotContain":"","useRegex":false,"episodeFilter":"","smartFilter":false,
					"previouslyMatchedEpisodes":null,"affectedFeeds":null,"ignoreDays":0,"lastMatch":"","torrentParams":{"tags":null,
					"skip_checking":false,"seed_mode":false}}`}},
			// E5 (round 9): both set are sent as given (a rule read from a server sending both)
			{name: "RSSTorrentParams (SkipChecking and SeedMode)", value: RSSAutoDownloadingRule{TorrentParams: &RSSTorrentParams{SkipChecking: Bool(false),
				SeedMode: Bool(true)}}, method: "rss/setRule", want: url.Values{"ruleName": {"r"}, "ruleDef": nil}, json: map[string]string{"ruleDef": `{"enabled":false,
					"priority":0,"mustContain":"","mustNotContain":"","useRegex":false,"episodeFilter":"","smartFilter":false,
					"previouslyMatchedEpisodes":null,"affectedFeeds":null,"ignoreDays":0,"lastMatch":"","torrentParams":{"tags":null,
					"skip_checking":false,"seed_mode":true}}`}},
			{name: "RSSAutoDownloadingRule (server defaults)", value: RSSAutoDownloadingRule{}, method: "rss/setRule",
				want: url.Values{"ruleName": {"r"}, "ruleDef": nil}, json: map[string]string{"ruleDef": `{"enabled":false,"priority":0,"mustContain":"",
					"mustNotContain":"","useRegex":false,"episodeFilter":"","smartFilter":false,"previouslyMatchedEpisodes":null,
					"affectedFeeds":null,"ignoreDays":0,"lastMatch":""}`}},
			// search: searchcontroller.cpp:102-109 (start), 171-175 (results), 246-248 (install), 257-259 (uninstall), 268-270 (enable)
			{name: "StartSearch", method: "search/start", want: url.Values{"pattern": {"a+b c"}, "plugins": {"one|two"}, "category": {"movies"}}},
			{name: "GetSearchResults", method: "search/results", want: url.Values{"id": {"1"}, "limit": {"2"}, "offset": {"-1"}}},
			{name: "InstallSearchPlugins", method: "search/installPlugin", want: url.Values{"sources": {"/p/a.py|https://h/b%7Cc.py"}}},
			{name: "UninstallSearchPlugins", method: "search/uninstallPlugin", want: url.Values{"names": {"one|two"}}},
			{name: "SetSearchPluginsEnabled", method: "search/enablePlugin", want: url.Values{"names": {"one|two"}, "enable": {"false"}}},
		}
		// the calls of the cases, by name
		calls := map[string]func(value any) error{
			"torrents/info": func(value any) error {
				filters := value.(TorrentListFilters)
				_, err := c.GetTorrentList(ctx, &filters)
				return err
			},
			"torrents/add": func(value any) error {
				options := value.(AddNewTorrentsOptions)
				_, err := c.AddNewTorrents(ctx, nil, []*url.URL{magnet}, &options)
				return err
			},
			"log/main": func(value any) error {
				filters := value.(LogFilters)
				_, err := c.GetLog(ctx, &filters)
				return err
			},
			"log/peers": func(value any) error {
				filters := value.(PeerLogFilters)
				_, err := c.GetPeerLog(ctx, &filters)
				return err
			},
			"torrentcreator/addTask": func(value any) error {
				_, err := c.AddTorrentCreatorTask(ctx, value.(TorrentCreatorTaskOptions))
				return err
			},
			"rss/addFeed": func(value any) error {
				options := value.(AddRSSFeedOptions)
				return c.AddRSSFeed(ctx, "http://feed/x", &options)
			},
			"torrents/setShareLimits": func(value any) error { return c.SetTorrentShareLimits(ctx, []string{"h1", "h2"}, value.(ShareLimits)) },
			"torrents/createCategory": func(value any) error {
				options := value.(CategoryOptions)
				return c.CreateCategory(ctx, "cat", &options)
			},
			"torrents/editCategory": func(value any) error {
				options := value.(CategoryOptions)
				return c.EditCategory(ctx, "cat", &options)
			},
			"torrents/editTracker": func(value any) error {
				return c.EditTorrentTracker(ctx, "h", "http://o/announce", value.(TorrentTrackerEdit))
			},
			"torrents/setSSLParameters": func(value any) error { return c.SetTorrentSSLParameters(ctx, "h", value.(TorrentSSLParameters)) },
			"transfer/setSpeedLimits":   func(value any) error { return c.SetSpeedLimits(ctx, value.(SpeedLimits)) },
			"rss/setRule":               func(value any) error { return c.SetRSSAutoDownloadingRule(ctx, "r", value.(RSSAutoDownloadingRule)) },
			"search/start": func(any) error {
				_, err := c.StartSearch(ctx, "a+b c", []string{"one", "two"}, "movies")
				return err
			},
			"search/results": func(any) error {
				_, err := c.GetSearchResults(ctx, 1, 2, -1)
				return err
			},
			"search/installPlugin":   func(any) error { return c.InstallSearchPlugins(ctx, []string{"/p/a.py", "https://h/b|c.py"}) },
			"search/uninstallPlugin": func(any) error { return c.UninstallSearchPlugins(ctx, []string{"one", "two"}) },
			"search/enablePlugin":    func(any) error { return c.SetSearchPluginsEnabled(ctx, []string{"one", "two"}, false) },
		}
		for _, tc := range cases {
			lock.Lock()
			requests = nil
			lock.Unlock()
			call, known := calls[tc.method]
			if !known {
				t.Fatalf("%s: no call for %s", tc.name, tc.method)
			}
			if err := call(tc.value); err != nil {
				t.Errorf("%s: %v", tc.name, err)
				continue
			}
			lock.Lock()
			got := slices.Clone(requests)
			lock.Unlock()
			if len(got) != 1 || got[0].method != tc.method {
				t.Errorf("%s: requests %+v, want one %s", tc.name, got, tc.method)
				continue
			}
			form := got[0].form
			for key, want := range tc.json {
				var gotValue, wantValue any
				if err := json.Unmarshal([]byte(form.Get(key)), &gotValue); err != nil {
					t.Errorf("%s: %s is not JSON: %v (%q)", tc.name, key, err, form.Get(key))
				}
				if err := json.Unmarshal([]byte(want), &wantValue); err != nil {
					t.Fatalf("%s: the expected %s is not JSON: %v", tc.name, key, err)
				}
				if !reflect.DeepEqual(gotValue, wantValue) {
					t.Errorf("%s: %s\n got %v\nwant %v", tc.name, key, gotValue, wantValue)
				}
				form[key] = nil
			}
			if !reflect.DeepEqual(form, tc.want) {
				t.Errorf("%s: form\n got %v\nwant %v", tc.name, form, tc.want)
			}
		}
		// every exported field of the option structs is set by a case (in the struct of a case, or nested in it)
		covered := map[reflect.Type]map[string]bool{}
		var mark func(value reflect.Value)
		mark = func(value reflect.Value) {
			for value.Kind() == reflect.Pointer {
				if value.IsNil() {
					return
				}
				value = value.Elem()
			}
			if value.Kind() != reflect.Struct || value.Type().PkgPath() != reflect.TypeOf(Client{}).PkgPath() {
				return
			}
			if covered[value.Type()] == nil {
				covered[value.Type()] = map[string]bool{}
			}
			for i := 0; i < value.NumField(); i++ {
				if field := value.Type().Field(i); field.IsExported() && !value.Field(i).IsZero() {
					covered[value.Type()][field.Name] = true
					mark(value.Field(i))
				}
			}
		}
		for _, tc := range cases {
			if tc.value != nil {
				mark(reflect.ValueOf(tc.value))
			}
		}
		for _, optionType := range []reflect.Type{reflect.TypeOf(TorrentListFilters{}), reflect.TypeOf(AddNewTorrentsOptions{}),
			reflect.TypeOf(LogFilters{}), reflect.TypeOf(PeerLogFilters{}), reflect.TypeOf(TorrentCreatorTaskOptions{}),
			reflect.TypeOf(AddRSSFeedOptions{}), reflect.TypeOf(ShareLimits{}), reflect.TypeOf(CategoryOptions{}),
			reflect.TypeOf(CategoryDownloadPath{}), reflect.TypeOf(TorrentTrackerEdit{}), reflect.TypeOf(TorrentSSLParameters{}),
			reflect.TypeOf(SpeedLimits{}), reflect.TypeOf(RSSAutoDownloadingRule{}), reflect.TypeOf(RSSTorrentParams{})} {
			for i := 0; i < optionType.NumField(); i++ {
				if field := optionType.Field(i); field.IsExported() && !covered[optionType][field.Name] {
					t.Errorf("%s.%s is set by no wire case of the golden table", optionType.Name(), field.Name)
				}
			}
		}
		// the parameters refused before any request: invalid PEM SSL parameters (the server refuses them too)
		lock.Lock()
		requests = nil
		lock.Unlock()
		for label, invalid := range map[string]TorrentSSLParameters{
			"not PEM":            {Certificate: "cert", PrivateKey: ssl.PrivateKey, DHParams: ssl.DHParams},
			"certificate type":   {Certificate: ssl.DHParams, PrivateKey: ssl.PrivateKey, DHParams: ssl.DHParams},
			"missing key":        {Certificate: ssl.Certificate, DHParams: ssl.DHParams},
			"DH parameters type": {Certificate: ssl.Certificate, PrivateKey: ssl.PrivateKey, DHParams: ssl.Certificate},
		} {
			if err := c.SetTorrentSSLParameters(ctx, "h", invalid); err == nil {
				t.Errorf("SetTorrentSSLParameters (%s): expected an error", label)
			}
			if _, err := c.AddNewTorrents(ctx, nil, []*url.URL{magnet}, &AddNewTorrentsOptions{SSLParameters: &invalid}); err == nil {
				t.Errorf("AddNewTorrents with SSL parameters (%s): expected an error", label)
			}
		}
		lock.Lock()
		if len(requests) != 0 {
			t.Errorf("%d requests sent with invalid SSL parameters, want none: %+v", len(requests), requests)
		}
		lock.Unlock()
		// C2 (round 9): X9.42 Diffie-Hellman parameters (`openssl dhparam -dsaparam`, OpenSSL 3) are sent as is
		// everywhere, as PKCS #3 ones: the server only requires them not empty (sslparameters.cpp:33)
		x942 := TorrentSSLParameters{Certificate: ssl.Certificate, PrivateKey: ssl.PrivateKey,
			DHParams: "-----BEGIN X9.42 DH PARAMETERS-----\nAAAA\n-----END X9.42 DH PARAMETERS-----\n"}
		for label, call := range map[string]func() error{
			"SetTorrentSSLParameters": func() error { return c.SetTorrentSSLParameters(ctx, "h", x942) },
			"AddNewTorrents": func() error {
				_, err := c.AddNewTorrents(ctx, nil, []*url.URL{magnet}, &AddNewTorrentsOptions{SSLParameters: &x942})
				return err
			},
			"SetRSSAutoDownloadingRule": func() error {
				return c.SetRSSAutoDownloadingRule(ctx, "r", RSSAutoDownloadingRule{TorrentParams: &RSSTorrentParams{SSLDHParams: &x942.DHParams}})
			},
		} {
			lock.Lock()
			requests = nil
			lock.Unlock()
			err := call()
			lock.Lock()
			sent := len(requests) == 1 && strings.Contains(fmt.Sprint(requests[0].form), "X9.42 DH PARAMETERS")
			lock.Unlock()
			if err != nil || !sent {
				t.Errorf("%s with X9.42 DH parameters: %v (sent: %t)", label, err, sent)
			}
		}
	})

}

// fakeBasicServer emulates the BasicAuth handling of qBittorrent ≥ 5.2 (WebApplication::processRequest and
// cookieSessionInitialize): a valid session cookie (SID) is accepted without checking the credentials; otherwise
// Basic credentials open a session and set its cookie (expiring after cookieLifetime when set; none when
// noCookie, a proxy removing it), wrong ones get a 401, confirmed by the 403 of a missing session answered to
// app/webapiVersion without credentials, and a banned client gets the 403 of the ban. A login checks its form.
type fakeBasicServer struct {
	lock             sync.Mutex
	password         string
	sessions         map[string]bool
	opened           int
	cookieLifetime   time.Duration
	noCookie         bool
	loginFails       bool     // a refused login answers "Fails." (qBittorrent ≤ 5.1)
	front            []string // the answers of the next requests (see setFront)
	unconfirmedProbe bool     // the next confirmation request answers 401 (a proxy requiring its own authentication)
	failures         int      // requests carrying refused credentials (Basic or login form)
	withoutSession   int      // API requests but the logins and confirmations without a valid session cookie
	requests         int      // API requests but the confirmations
	// hold makes the server hold the next request until release is closed (entered tells it arrived), then answer
	// it with a confirmed 401 when failHeld
	held     atomic.Bool
	failHeld atomic.Bool
	entered  chan struct{}
	release  chan struct{}
}

func newFakeBasicServer(password string) *fakeBasicServer {
	return &fakeBasicServer{password: password, sessions: map[string]bool{}}
}

// setFront makes the next request answered by: "409" / "404" an API error once the session is open, "403" an
// AccessDenied error, "ban" the 403 of a banned IP (the credentials not checked), "502" the page of a proxy,
// "unconfirmed401" the 401 of a proxy requiring its own authentication (and its confirmation too), "page" a portal
// page, "close" a closed connection.
func (f *fakeBasicServer) setFront(answers ...string) {
	f.lock.Lock()
	defer f.lock.Unlock()
	f.front = append(f.front, answers...)
}

func (f *fakeBasicServer) hold() {
	f.entered, f.release = make(chan struct{}, 1), make(chan struct{})
	f.held.Store(true)
}

func (f *fakeBasicServer) counts() (failures, withoutSession int) {
	f.lock.Lock()
	defer f.lock.Unlock()
	return f.failures, f.withoutSession
}

func (f *fakeBasicServer) requestCount() int {
	f.lock.Lock()
	defer f.lock.Unlock()
	return f.requests
}

func (f *fakeBasicServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.lock.Lock()
	if strings.HasSuffix(r.URL.Path, "/app/webapiVersion") && r.Header.Get(authorizationHeader) == "" {
		unconfirmed := f.unconfirmedProbe
		f.unconfirmedProbe = false
		f.lock.Unlock()
		if unconfirmed {
			writeServerError(w, http.StatusUnauthorized, "")
			return
		}
		writeServerError(w, http.StatusForbidden, "") // the 403 of a missing session: confirms the 401
		return
	}
	f.requests++
	var front string
	if len(f.front) > 0 {
		front, f.front = f.front[0], f.front[1:]
	}
	f.lock.Unlock()
	switch front {
	case "403":
		writeServerError(w, http.StatusForbidden, "Cannot write to directory")
		return
	case "ban":
		writeServerError(w, http.StatusForbidden, "Your IP address has been banned after too many failed authentication attempts.")
		return
	case "502":
		w.Header().Set(contentTypeHeader, "text/html")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, "<html><body><h1>502 Bad Gateway</h1></body></html>")
		return
	case "unconfirmed401":
		f.lock.Lock()
		f.unconfirmedProbe = true
		f.lock.Unlock()
		writeServerError(w, http.StatusUnauthorized, "")
		return
	case "page":
		w.Header().Set(contentTypeHeader, "text/html")
		_, _ = io.WriteString(w, "<html><body>portal</body></html>")
		return
	case "close":
		conn, _, _ := w.(http.Hijacker).Hijack()
		_ = conn.Close()
		return
	}
	if f.held.CompareAndSwap(true, false) {
		f.entered <- struct{}{}
		<-f.release
		if f.failHeld.Load() {
			f.lock.Lock()
			f.failures++
			f.lock.Unlock()
			writeServerError(w, http.StatusUnauthorized, "")
			return
		}
	}
	f.lock.Lock()
	defer f.lock.Unlock()
	isLogin := strings.HasSuffix(r.URL.Path, "/auth/login")
	isLogout := strings.HasSuffix(r.URL.Path, "/auth/logout")
	cookie, err := r.Cookie("SID")
	if !isLogin && err == nil && f.sessions[cookie.Value] {
		if isLogout {
			delete(f.sessions, cookie.Value)
			http.SetCookie(w, &http.Cookie{Name: "SID", Path: "/", MaxAge: -1})
			return
		}
	} else {
		if !isLogin {
			f.withoutSession++
		}
		_, basicPassword, basic := r.BasicAuth()
		switch {
		case isLogin && r.PostFormValue("password") != f.password && f.loginFails:
			f.failures++
			w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
			_, _ = io.WriteString(w, "Fails.")
			return
		case isLogin && r.PostFormValue("password") != f.password, !isLogin && basic && basicPassword != f.password:
			f.failures++
			writeServerError(w, http.StatusUnauthorized, "")
			return
		case !isLogin && !basic:
			writeServerError(w, http.StatusForbidden, "") // the 403 of a missing session
			return
		}
		f.opened++
		sid := base64.StdEncoding.EncodeToString(fmt.Appendf(nil, "session %16d", f.opened))
		f.sessions[sid] = true
		if !f.noCookie {
			sessionCookie := &http.Cookie{Name: "SID", Value: sid, Path: "/"}
			if f.cookieLifetime > 0 {
				sessionCookie.Expires = time.Now().Add(f.cookieLifetime)
			}
			http.SetCookie(w, sessionCookie)
		}
		if isLogout {
			delete(f.sessions, sid)
			return
		}
	}
	switch front {
	case "409":
		writeServerError(w, http.StatusConflict, "Torrent queueing must be enabled")
	case "404":
		writeServerError(w, http.StatusNotFound, "Endpoint does not exist")
	default:
		w.Header().Set(contentTypeHeader, contentTypeHeaderTextPlainUTF8)
		if isLogin {
			_, _ = io.WriteString(w, "Ok.")
		} else {
			_, _ = io.WriteString(w, "v5.3.1")
		}
	}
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
