//! Native TCP stand-in servers: one HTTP/1.1 listener per declared service. Every request the
//! app makes is a call the test can list and answer by id ("llm#1", "llm#2", ...).

use std::collections::BTreeMap;
use std::io::{self, Read, Write};
use std::net::{Shutdown, TcpListener, TcpStream};
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Condvar, Mutex};
use std::thread::{self, JoinHandle};
use std::time::{Duration, Instant};
use tear_mbt_core::services::codec::{HeadFraming, CHUNKED_TERMINATOR};
use tear_mbt_core::services::http::parse_request;
use tear_mbt_core::test::ReplyPart;
use tear_protocol::wire::{decode_open_call_body, HeaderValue, OpenCall};

/// How long a snapshot waits for request readers that have started (default 500 ms).
pub const CALLS_WAIT: Duration = Duration::from_millis(500);

/// How long a snapshot waits for a connection accepted during it to send its first byte.
const NEW_CALL_GRACE: Duration = Duration::from_millis(250);

const READ_POLL: Duration = Duration::from_millis(25);
const SHUTDOWN_JOIN_WAIT: Duration = Duration::from_millis(500);

/// A request the app sent, as a call the test may answer.
struct Call {
    method: String,
    path: String,
    headers: BTreeMap<String, HeaderValue>,
    body: Box<serde_json::value::RawValue>,
}

struct Conn {
    service: String,
    /// Kept for delivery by id; the reader has a clone of its own.
    stream: TcpStream,
    framing: HeadFraming,
    /// Whether the app has sent its first byte of the request.
    started: bool,
    /// When the connection was accepted: a snapshot gives a new connection a moment to start.
    accepted_at: Instant,
    /// Set once the reader has the whole request (or gave up).
    reader_done: bool,
    call: Option<Call>,
}

struct State {
    conns: BTreeMap<String, Conn>,
    /// The last call number each service was given, in arrival order.
    next: BTreeMap<String, u64>,
}

struct Shared {
    state: Mutex<State>,
    condvar: Condvar,
    epoch: AtomicU64,
    stopping: AtomicBool,
    readers: Mutex<Vec<JoinHandle<()>>>,
    /// Rewrites ephemeral 127.0.0.1:<port> and localhost:<port> stand-in addresses to
    /// canonical <service>.tear.test in observed request headers, longest first.
    host_rewrites: Vec<(String, String)>,
}

/// Local 127.0.0.1 HTTP/1.1 stand-in servers, one per declared external service.
pub struct NativeServices {
    base_urls: BTreeMap<String, String>,
    listeners: Vec<(String, TcpListener)>,
    shared: Arc<Shared>,
    stopped: bool,
}

impl NativeServices {
    /// Starts one local stand-in server on an ephemeral port for each service in services.
    pub fn start(services: &[String]) -> io::Result<Self> {
        let mut base_urls = BTreeMap::new();
        let mut bound: Vec<(String, TcpListener)> = Vec::with_capacity(services.len());
        let mut host_rewrites: Vec<(String, String)> = Vec::with_capacity(services.len());

        for service in services {
            if base_urls.contains_key(service) {
                continue;
            }
            let listener = TcpListener::bind("127.0.0.1:0")?;
            listener.set_nonblocking(false)?;
            let addr = listener.local_addr()?;
            base_urls.insert(service.clone(), format!("http://{addr}"));
            let canonical = format!("{service}.tear.test");
            host_rewrites.push((addr.to_string(), canonical.clone()));
            host_rewrites.push((format!("localhost:{}", addr.port()), canonical));
            bound.push((service.clone(), listener));
        }
        // Longest-first so a 4-digit port prefix never shadows a 5-digit port.
        host_rewrites.sort_by(|a, b| b.0.len().cmp(&a.0.len()).then_with(|| a.0.cmp(&b.0)));

        let shared = Arc::new(Shared {
            state: Mutex::new(State {
                conns: BTreeMap::new(),
                next: BTreeMap::new(),
            }),
            condvar: Condvar::new(),
            epoch: AtomicU64::new(0),
            stopping: AtomicBool::new(false),
            readers: Mutex::new(Vec::new()),
            host_rewrites,
        });

        for (_, listener) in &bound {
            listener.set_nonblocking(true)?;
        }

        Ok(Self {
            base_urls,
            listeners: bound,
            shared,
            stopped: false,
        })
    }

    /// Returns a map from service name to base URL.
    pub fn base_urls(&self) -> &BTreeMap<String, String> {
        &self.base_urls
    }

    /// Starts the next trial on the same ports: connections still open are reset and calls not
    /// answered are dropped, so a warm host keeps its service URLs.
    pub fn reset_trial(&mut self) {
        let conns: Vec<Conn> = {
            let mut state = self.shared.state.lock().unwrap_or_else(|e| e.into_inner());
            self.shared.epoch.fetch_add(1, Ordering::AcqRel);
            state.next.clear();
            std::mem::take(&mut state.conns).into_values().collect()
        };
        for conn in conns {
            reset_stream(conn.stream);
        }
        self.shared.condvar.notify_all();
    }

    /// The calls the app holds open, in arrival order per service. Accepts connections waiting
    /// on the listeners, waits up to CALLS_WAIT for request readers that have started, and
    /// prunes connections whose peer closed.
    pub fn calls(&mut self) -> io::Result<Vec<OpenCall>> {
        let deadline = Instant::now() + CALLS_WAIT;
        let new_deadline = Instant::now() + NEW_CALL_GRACE;
        let began = Instant::now();
        let mut state = self.shared.state.lock().unwrap_or_else(|e| e.into_inner());
        loop {
            drop(state);
            accept_pending(self);
            state = self.shared.state.lock().unwrap_or_else(|e| e.into_inner());
            prune_closed(&mut state);
            let now = Instant::now();
            let waiting_started = state
                .conns
                .values()
                .any(|conn| conn.started && !conn.reader_done);
            let waiting_new = state
                .conns
                .values()
                .any(|conn| !conn.reader_done && conn.accepted_at >= began);
            let limit = if waiting_started {
                deadline
            } else if waiting_new {
                new_deadline
            } else {
                break;
            };
            if now >= limit {
                break;
            }
            let (next, _) = self
                .shared
                .condvar
                .wait_timeout(state, (limit - now).min(Duration::from_millis(5)))
                .unwrap_or_else(|e| e.into_inner());
            state = next;
        }
        let mut out: Vec<(u64, OpenCall)> = Vec::with_capacity(state.conns.len());
        for (id, conn) in &state.conns {
            let Some(call) = &conn.call else {
                continue;
            };
            let (service, n) = split_call_id(id).unwrap_or((conn.service.as_str(), 0));
            out.push((
                n,
                OpenCall {
                    id: id.clone(),
                    service: service.to_owned(),
                    method: call.method.clone(),
                    path: call.path.clone(),
                    headers: call.headers.clone(),
                    body: call.body.clone(),
                    started: conn.started,
                },
            ));
        }
        out.sort_by(|a, b| {
            a.1.service
                .cmp(&b.1.service)
                .then_with(|| a.0.cmp(&b.0))
                .then_with(|| a.1.id.cmp(&b.1.id))
        });
        Ok(out.into_iter().map(|(_, call)| call).collect())
    }

    /// Answers (or ends) the open call with part. A finished call is no longer listed.
    pub fn deliver(&mut self, call: &str, part: &ReplyPart) -> io::Result<()> {
        self.deliver_with_timeout(call, part, crate::host_link::default_call_timeout())
    }

    fn deliver_with_timeout(
        &mut self,
        call: &str,
        part: &ReplyPart,
        timeout: Duration,
    ) -> io::Result<()> {
        accept_pending(self);
        let mut state = self.shared.state.lock().unwrap_or_else(|e| e.into_inner());
        let Some(mut conn) = state.conns.remove(call) else {
            return Err(io::Error::new(
                io::ErrorKind::NotFound,
                format!("no open call {call:?}"),
            ));
        };
        let result = match part {
            ReplyPart::Send { bytes } => {
                conn.framing.observe(bytes);
                write_bounded(&mut conn.stream, bytes, timeout)
            }
            ReplyPart::Respond { bytes } => {
                conn.framing.observe(bytes);
                write_bounded(&mut conn.stream, bytes, timeout)
                    .and_then(|()| finish_stream(&mut conn, timeout))
            }
            ReplyPart::End => finish_stream(&mut conn, timeout),
            ReplyPart::Cut => {
                reset_stream(conn.stream);
                self.shared.condvar.notify_all();
                return Ok(());
            }
        };
        match result {
            Ok(()) => {
                if matches!(part, ReplyPart::Send { .. }) {
                    state.conns.insert(call.to_owned(), conn);
                }
                self.shared.condvar.notify_all();
                Ok(())
            }
            Err(err) => {
                reset_stream(conn.stream);
                self.shared.condvar.notify_all();
                Err(err)
            }
        }
    }

    /// Stops all stand-ins and closes all connections.
    pub fn shutdown(&mut self) {
        if self.stopped {
            return;
        }
        self.stopped = true;
        self.shared.stopping.store(true, Ordering::Release);

        {
            let mut state = self.shared.state.lock().unwrap_or_else(|e| e.into_inner());
            for (_, conn) in std::mem::take(&mut state.conns) {
                let _ = conn.stream.shutdown(Shutdown::Both);
            }
        }
        self.shared.condvar.notify_all();

        self.listeners.clear();

        let readers = {
            let mut guard = self
                .shared
                .readers
                .lock()
                .unwrap_or_else(|e| e.into_inner());
            std::mem::take(&mut *guard)
        };
        join_bounded(readers, SHUTDOWN_JOIN_WAIT);
    }
}

impl Drop for NativeServices {
    fn drop(&mut self) {
        self.shutdown();
    }
}

/// The service and call number in an id like "llm#3".
fn split_call_id(id: &str) -> Option<(&str, u64)> {
    let (service, n) = id.rsplit_once('#')?;
    Some((service, n.parse().ok()?))
}

/// Accepts every connection waiting on the listeners, giving each a reader of its own.
fn accept_pending(services: &mut NativeServices) {
    let shared = Arc::clone(&services.shared);
    for (service, listener) in &services.listeners {
        loop {
            match listener.accept() {
                Ok((stream, _)) => {
                    if shared.stopping.load(Ordering::Acquire) {
                        let _ = stream.shutdown(Shutdown::Both);
                        break;
                    }
                    let epoch = shared.epoch.load(Ordering::Acquire);
                    let Ok(read_stream) = stream.try_clone() else {
                        let _ = stream.shutdown(Shutdown::Both);
                        continue;
                    };
                    let id = {
                        let mut state = shared.state.lock().unwrap_or_else(|e| e.into_inner());
                        let next = state.next.entry(service.clone()).or_insert(0);
                        *next += 1;
                        format!("{service}#{next}")
                    };
                    {
                        let mut state = shared.state.lock().unwrap_or_else(|e| e.into_inner());
                        state.conns.insert(
                            id.clone(),
                            Conn {
                                service: service.clone(),
                                stream,
                                framing: HeadFraming::default(),
                                started: false,
                                accepted_at: Instant::now(),
                                reader_done: false,
                                call: None,
                            },
                        );
                    }
                    let shared_reader = Arc::clone(&shared);
                    let handle = thread::spawn(move || {
                        read_one_request(read_stream, id, epoch, shared_reader);
                    });
                    let mut readers = shared.readers.lock().unwrap_or_else(|e| e.into_inner());
                    readers.retain(|h| !h.is_finished());
                    readers.push(handle);
                }
                Err(e) => {
                    if e.kind() == io::ErrorKind::Interrupted {
                        continue;
                    }
                    break;
                }
            }
        }
    }
}

fn remove_call(shared: &Shared, id: &str, epoch: u64) {
    let mut state = shared.state.lock().unwrap_or_else(|e| e.into_inner());
    if shared.epoch.load(Ordering::Acquire) == epoch {
        state.conns.remove(id);
    }
    drop(state);
    shared.condvar.notify_all();
}

/// Reads one request from the connection and records it as the call id. Extra bytes after the
/// first request (pipelining) are ignored: one connection is one call here.
fn read_one_request(mut stream: TcpStream, id: String, epoch: u64, shared: Arc<Shared>) {
    let _ = stream.set_read_timeout(Some(READ_POLL));
    let mut buf = Vec::new();
    let mut chunk = [0u8; 4096];
    loop {
        if shared.stopping.load(Ordering::Acquire) {
            let _ = stream.shutdown(Shutdown::Both);
            remove_call(&shared, &id, epoch);
            return;
        }
        if shared.epoch.load(Ordering::Acquire) != epoch {
            reset_stream(stream);
            remove_call(&shared, &id, epoch);
            return;
        }
        match stream.read(&mut chunk) {
            Ok(0) => {
                let _ = stream.shutdown(Shutdown::Both);
                remove_call(&shared, &id, epoch);
                return;
            }
            Ok(n) => {
                {
                    let mut state = shared.state.lock().unwrap_or_else(|e| e.into_inner());
                    if let Some(conn) = state.conns.get_mut(&id) {
                        conn.started = true;
                    }
                }
                shared.condvar.notify_all();
                buf.extend_from_slice(&chunk[..n]);
                match parse_request(&buf) {
                    Ok(None) => continue,
                    Ok(Some((parsed, _consumed))) => {
                        let mut headers: BTreeMap<String, HeaderValue> = BTreeMap::new();
                        for (name, value) in parsed.headers {
                            let value = rewrite_host_value(&value, &shared.host_rewrites);
                            match headers.entry(name) {
                                std::collections::btree_map::Entry::Vacant(e) => {
                                    e.insert(HeaderValue::One(value));
                                }
                                std::collections::btree_map::Entry::Occupied(mut e) => {
                                    match e.get_mut() {
                                        HeaderValue::One(first) => {
                                            let first = std::mem::take(first);
                                            *e.get_mut() = HeaderValue::Many(vec![first, value]);
                                        }
                                        HeaderValue::Many(values) => values.push(value),
                                    }
                                }
                            }
                        }
                        let content_type = headers
                            .iter()
                            .find(|(name, _)| name.eq_ignore_ascii_case("content-type"))
                            .map(|(_, value)| match value {
                                HeaderValue::One(v) => v.clone(),
                                HeaderValue::Many(vs) => vs.join(", "),
                            });
                        let body = decode_open_call_body(content_type.as_deref(), &parsed.body);
                        let call = Call {
                            method: parsed.method,
                            path: parsed.path,
                            headers,
                            body,
                        };
                        let mut state = shared.state.lock().unwrap_or_else(|e| e.into_inner());
                        if shared.epoch.load(Ordering::Acquire) != epoch {
                            drop(state);
                            reset_stream(stream);
                            remove_call(&shared, &id, epoch);
                            return;
                        }
                        if let Some(conn) = state.conns.get_mut(&id) {
                            conn.call = Some(call);
                            conn.reader_done = true;
                        }
                        drop(state);
                        shared.condvar.notify_all();
                        // The connection stays in conns, its stream kept for delivery.
                        return;
                    }
                    Err(reason) => {
                        let resp = tear_mbt_core::services::codec::text_response(
                            400,
                            &format!("bad request: {reason}"),
                        );
                        let _ = write_bounded(
                            &mut stream,
                            &resp,
                            crate::host_link::default_call_timeout(),
                        );
                        let _ = stream.shutdown(Shutdown::Both);
                        remove_call(&shared, &id, epoch);
                        return;
                    }
                }
            }
            Err(e)
                if e.kind() == io::ErrorKind::WouldBlock
                    || e.kind() == io::ErrorKind::TimedOut
                    || e.kind() == io::ErrorKind::Interrupted =>
            {
                continue;
            }
            Err(_) => {
                let _ = stream.shutdown(Shutdown::Both);
                remove_call(&shared, &id, epoch);
                return;
            }
        }
    }
}

fn prune_closed(state: &mut State) {
    state.conns.retain(|_, conn| !peer_closed(&conn.stream));
}

/// Whether the peer has closed its end (EOF or a reset), without consuming its bytes.
fn peer_closed(stream: &TcpStream) -> bool {
    #[cfg(unix)]
    {
        use std::os::fd::AsRawFd;
        let mut byte = 0u8;
        // SAFETY: stream holds an open descriptor for this call, and the buffer is one byte.
        let n = unsafe {
            libc::recv(
                stream.as_raw_fd(),
                (&raw mut byte).cast(),
                1,
                libc::MSG_PEEK | libc::MSG_DONTWAIT,
            )
        };
        if n == 0 {
            return true;
        }
        if n < 0 {
            let kind = io::Error::last_os_error().kind();
            return matches!(
                kind,
                io::ErrorKind::ConnectionReset
                    | io::ErrorKind::ConnectionAborted
                    | io::ErrorKind::BrokenPipe
            );
        }
        false
    }
    #[cfg(not(unix))]
    {
        let _ = stream;
        false
    }
}

fn finish_stream(conn: &mut Conn, timeout: Duration) -> io::Result<()> {
    if conn.framing.is_chunked() {
        write_bounded(&mut conn.stream, CHUNKED_TERMINATOR, timeout)?;
    }
    let _ = conn.stream.shutdown(Shutdown::Both);
    Ok(())
}

/// Writes bytes within one total deadline, so a client that stops reading cannot wedge the
/// stand-in. Timeouts report the stopped reader instead of hiding the cause.
fn write_bounded(stream: &mut TcpStream, bytes: &[u8], timeout: Duration) -> io::Result<()> {
    let deadline = Instant::now() + timeout;
    let mut remaining = bytes;
    while !remaining.is_empty() {
        let left = deadline.saturating_duration_since(Instant::now());
        if left.is_zero() {
            return Err(stopped_reader_error(timeout));
        }
        // A zero duration disables SO_SNDTIMEO on Unix; keep the wait at least 1 ms.
        let wait = left.min(timeout).max(Duration::from_millis(1));
        stream.set_write_timeout(Some(wait))?;
        match stream.write(remaining) {
            Ok(0) => {
                return Err(io::Error::new(
                    io::ErrorKind::WriteZero,
                    "service reader stopped reading: write made no progress",
                ));
            }
            Ok(n) => remaining = &remaining[n..],
            Err(err) if err.kind() == io::ErrorKind::Interrupted => {}
            Err(err)
                if err.kind() == io::ErrorKind::WouldBlock
                    || err.kind() == io::ErrorKind::TimedOut =>
            {
                if Instant::now() >= deadline {
                    return Err(stopped_reader_error(timeout));
                }
            }
            Err(err) => {
                return Err(match err.kind() {
                    io::ErrorKind::BrokenPipe
                    | io::ErrorKind::ConnectionReset
                    | io::ErrorKind::ConnectionAborted => {
                        io::Error::new(err.kind(), format!("service reader stopped reading: {err}"))
                    }
                    _ => err,
                });
            }
        }
    }
    stream.flush()
}

fn stopped_reader_error(timeout: Duration) -> io::Error {
    io::Error::new(
        io::ErrorKind::TimedOut,
        format!(
            "service reader stopped reading: no write for {} (call timed out; set {} to raise it)",
            crate::host_link::format_write_timeout(timeout),
            crate::host_link::CALL_TIMEOUT_ENV
        ),
    )
}

/// Rewrites ephemeral stand-in host:port occurrences in val using rewrites (sorted
/// longest-first), requiring the byte immediately following a match not to be an ASCII digit
/// so e.g. 127.0.0.1:4123 cannot clobber 127.0.0.1:41234.
pub(crate) fn rewrite_host_value(val: &str, rewrites: &[(String, String)]) -> String {
    if rewrites.is_empty() {
        return val.to_owned();
    }
    let bytes = val.as_bytes();
    let mut out = String::with_capacity(val.len());
    let mut i = 0;
    while i < val.len() {
        let mut matched = false;
        for (from, to) in rewrites {
            if val[i..].starts_with(from.as_str()) {
                let after = i + from.len();
                if !bytes.get(after).is_some_and(u8::is_ascii_digit) {
                    out.push_str(to);
                    i = after;
                    matched = true;
                    break;
                }
            }
        }
        if !matched {
            let ch = val[i..].chars().next().expect("i < val.len()");
            out.push(ch);
            i += ch.len_utf8();
        }
    }
    out
}

fn join_bounded(handles: Vec<JoinHandle<()>>, budget: Duration) {
    let deadline = Instant::now() + budget;
    let mut pending = handles;
    while !pending.is_empty() && Instant::now() < deadline {
        let mut still_running = Vec::new();
        for h in pending {
            if h.is_finished() {
                let _ = h.join();
            } else {
                still_running.push(h);
            }
        }
        pending = still_running;
        if !pending.is_empty() {
            thread::sleep(Duration::from_millis(2));
        }
    }
    for h in pending {
        if h.is_finished() {
            let _ = h.join();
        }
    }
}

#[cfg(unix)]
fn reset_stream(stream: TcpStream) {
    use std::os::fd::AsRawFd;

    let linger = libc::linger {
        l_onoff: 1,
        l_linger: 0,
    };
    // SAFETY: stream holds an open socket descriptor for this call and linger
    // is a properly initialized libc::linger whose size matches socklen_t.
    // Setting SO_LINGER with l_onoff=1, l_linger=0 makes closing the socket send
    // a TCP RST instead of a graceful FIN.
    let rc = unsafe {
        libc::setsockopt(
            stream.as_raw_fd(),
            libc::SOL_SOCKET,
            libc::SO_LINGER,
            (&raw const linger).cast(),
            std::mem::size_of_val(&linger) as libc::socklen_t,
        )
    };
    if rc < 0 {
        let _ = stream.shutdown(Shutdown::Both);
    }
    drop(stream);
}

#[cfg(not(unix))]
fn reset_stream(stream: TcpStream) {
    let _ = stream.shutdown(Shutdown::Both);
    drop(stream);
}

#[cfg(test)]
mod tests {
    use super::*;

    fn connect_and_send(url: &str) -> TcpStream {
        let mut stream = TcpStream::connect(url.trim_start_matches("http://")).expect("connects");
        let request = "POST /pay HTTP/1.1\r\nHost: llm.tear.test\r\nContent-Type: application/json\r\nContent-Length: 2\r\nConnection: close\r\n\r\n{}";
        stream.write_all(request.as_bytes()).unwrap();
        stream.flush().unwrap();
        stream
    }

    fn ok_response(body_len: usize) -> Vec<u8> {
        let header =
            format!("HTTP/1.1 200 OK\r\nContent-Length: {body_len}\r\nConnection: close\r\n\r\n");
        let mut response = header.into_bytes();
        response.resize(response.len() + body_len, b'x');
        response
    }

    #[test]
    fn a_large_reply_to_a_reading_client_completes() {
        let mut services = NativeServices::start(&["llm".to_owned()]).expect("starts");
        let url = services.base_urls()["llm"].clone();
        let mut client = connect_and_send(&url);
        let call = services.calls().unwrap().remove(0);
        let response = ok_response(12 * 1024 * 1024);
        let expected_len = response.len();
        let reader = thread::spawn(move || {
            let mut got = Vec::new();
            client.read_to_end(&mut got).unwrap();
            got
        });
        services
            .deliver_with_timeout(
                &call.id,
                &ReplyPart::Respond { bytes: response },
                Duration::from_secs(10),
            )
            .expect("delivers a large reply while the client reads");
        let got = reader.join().unwrap();
        assert_eq!(got.len(), expected_len);
        assert!(got.ends_with(b"xxxx"));
    }

    #[test]
    fn a_stopped_reader_write_is_bounded_and_reported() {
        let mut services = NativeServices::start(&["llm".to_owned()]).expect("starts");
        let url = services.base_urls()["llm"].clone();
        let _client = connect_and_send(&url);
        let call = services.calls().unwrap().remove(0);
        let response = ok_response(64 * 1024 * 1024);
        let started = Instant::now();
        let err = services
            .deliver_with_timeout(
                &call.id,
                &ReplyPart::Respond { bytes: response },
                Duration::from_millis(150),
            )
            .expect_err("a reader that stopped reading must time out");
        let waited = started.elapsed();
        assert_eq!(err.kind(), io::ErrorKind::TimedOut, "{err}");
        let message = err.to_string();
        assert!(message.contains("stopped reading"), "{message}");
        assert!(message.contains("timed out"), "{message}");
        assert!(
            waited < Duration::from_secs(2),
            "bounded write took {waited:?}"
        );
        assert!(
            services.calls().unwrap().is_empty(),
            "a failed delivery must close and remove its call"
        );
    }

    #[test]
    fn stopped_reader_respects_call_timeout_env() {
        if std::env::var_os("TEAR_NATIVE_STOPPED_READER_CHILD").is_some() {
            let mut services = NativeServices::start(&["llm".to_owned()]).expect("starts");
            let url = services.base_urls()["llm"].clone();
            let _client = connect_and_send(&url);
            let call = services.calls().unwrap().remove(0);
            let response = ok_response(64 * 1024 * 1024);
            let started = Instant::now();
            let err = services
                .deliver(&call.id, &ReplyPart::Respond { bytes: response })
                .expect_err("a reader that stopped reading must time out");
            let waited = started.elapsed();
            assert_eq!(err.kind(), io::ErrorKind::TimedOut, "{err}");
            assert!(err.to_string().contains("no write for 0.1s"), "{err}");
            assert!(
                waited < Duration::from_secs(3),
                "bounded write took {waited:?}"
            );
            return;
        }
        let output = std::process::Command::new(std::env::current_exe().expect("test binary"))
            .arg("--exact")
            .arg("services::native::tests::stopped_reader_respects_call_timeout_env")
            .arg("--nocapture")
            .env("TEAR_CALL_TIMEOUT_MS", "100")
            .env("TEAR_NATIVE_STOPPED_READER_CHILD", "1")
            .output()
            .expect("runs the child test");
        assert!(
            output.status.success(),
            "child failed:\nstdout: {}\nstderr: {}",
            String::from_utf8_lossy(&output.stdout),
            String::from_utf8_lossy(&output.stderr)
        );
    }

    #[test]
    fn rewrite_host_value_respects_port_digit_boundaries_and_localhost() {
        let mut rewrites = vec![
            ("127.0.0.1:4123".to_owned(), "short.tear.test".to_owned()),
            ("localhost:4123".to_owned(), "short.tear.test".to_owned()),
            ("127.0.0.1:41234".to_owned(), "long.tear.test".to_owned()),
            ("localhost:41234".to_owned(), "long.tear.test".to_owned()),
        ];
        rewrites.sort_by(|a, b| b.0.len().cmp(&a.0.len()).then_with(|| a.0.cmp(&b.0)));

        assert_eq!(
            rewrite_host_value("127.0.0.1:4123", &rewrites),
            "short.tear.test"
        );
        assert_eq!(
            rewrite_host_value("127.0.0.1:41234", &rewrites),
            "long.tear.test"
        );
        assert_eq!(
            rewrite_host_value("http://localhost:4123/v1", &rewrites),
            "http://short.tear.test/v1"
        );
        assert_eq!(
            rewrite_host_value("http://127.0.0.1:41239/v1", &rewrites),
            "http://127.0.0.1:41239/v1"
        );
        assert_eq!(
            rewrite_host_value("http://localhost:41239/v1", &rewrites),
            "http://localhost:41239/v1"
        );
    }
}
