const joinForm = document.querySelector("#join-form");
const nameInput = document.querySelector("#name");
const roomInput = document.querySelector("#room");
const connectButton = document.querySelector("#connect-button");
const disconnectButton = document.querySelector("#disconnect-button");
const muteButton = document.querySelector("#mute-button");
const statusDot = document.querySelector("#status-dot");
const statusText = document.querySelector("#status-text");
const participantList = document.querySelector("#participant-list");
const participantCount = document.querySelector("#participant-count");
const chatForm = document.querySelector("#chat-form");
const chatInput = document.querySelector("#chat-input");
const chatSendButton = document.querySelector("#chat-send-button");
const chatList = document.querySelector("#chat-list");
const remoteAudioRoot = document.querySelector("#remote-audio");

const state = {
  socket: null,
  pc: null,
  localStream: null,
  remoteStreams: new Map(),
  participantId: "",
  participants: [],
  muted: false,
  signalingQueue: Promise.resolve(),
};

joinForm.addEventListener("submit", async (event) => {
  event.preventDefault();
  connectButton.disabled = true;

  try {
    await connect();
  } catch (error) {
    console.error(error);
    setStatus("Disconnected", "The connection failed. Check microphone access and try again.", "idle");
    disconnect();
  } finally {
    if (!state.socket || state.socket.readyState !== WebSocket.OPEN) {
      connectButton.disabled = false;
    }
  }
});

disconnectButton.addEventListener("click", () => {
  disconnect();
});

chatForm.addEventListener("submit", (event) => {
  event.preventDefault();

  if (!state.socket || state.socket.readyState !== WebSocket.OPEN) {
    return;
  }

  const text = chatInput.value.trim();
  if (!text) {
    return;
  }

  state.socket.send(
    JSON.stringify({
      type: "chat",
      message: text,
    }),
  );

  chatInput.value = "";
});

muteButton.addEventListener("click", () => {
  if (!state.localStream) {
    return;
  }

  state.muted = !state.muted;
  for (const track of state.localStream.getAudioTracks()) {
    track.enabled = !state.muted;
  }

  muteButton.textContent = state.muted ? "Unmute" : "Mute";
  setStatus(
    "Connected",
    state.muted ? "Connected — microphone muted." : "Connected — microphone live.",
    "connected",
  );
});

async function connect() {
  if (state.socket || state.pc) {
    disconnect();
  }

  setStatus("Connecting", "Requesting microphone access…", "connecting");
  state.localStream = await navigator.mediaDevices.getUserMedia({
    audio: {
      echoCancellation: true,
      noiseSuppression: true,
      autoGainControl: true,
    },
  });

  state.pc = new RTCPeerConnection({
    iceServers: [{ urls: "stun:stun.l.google.com:19302" }],
  });

  for (const track of state.localStream.getAudioTracks()) {
    state.pc.addTrack(track, state.localStream);
  }

  state.pc.addEventListener("track", handleRemoteTrack);
  state.pc.addEventListener("connectionstatechange", handleConnectionStateChange);

  const socket = new WebSocket(webSocketURL());
  state.socket = socket;

  socket.addEventListener("message", (event) => {
    state.signalingQueue = state.signalingQueue
      .then(() => handleSignalMessage(event.data))
      .catch((error) => {
        console.error(error);
        setStatus("Disconnected", "A signaling error occurred.", "idle");
        disconnect();
      });
  });

  socket.addEventListener("close", () => {
    if (state.socket === socket) {
      setStatus("Disconnected", "Not connected.", "idle");
      disconnect(false);
    }
  });

  socket.addEventListener("error", () => {
    setStatus("Disconnected", "The signaling socket hit an error.", "idle");
  });

  await waitForSocketOpen(socket);

  socket.send(
    JSON.stringify({
      type: "join",
      room: roomInput.value,
      name: nameInput.value,
    }),
  );
}

async function handleSignalMessage(payload) {
  const message = JSON.parse(payload);

  switch (message.type) {
    case "ready":
      state.participantId = message.participantId || "";
      setConnectedUI(true);
      setStatus("Connecting", `Joined room "${message.room}". Starting WebRTC…`, "connecting");
      await startInitialOffer();
      break;

    case "answer":
      await state.pc.setRemoteDescription({ type: "answer", sdp: message.sdp });
      setStatus(
        "Connected",
        state.muted ? "Connected — microphone muted." : "Connected — microphone live.",
        "connected",
      );
      break;

    case "offer":
      await state.pc.setRemoteDescription({ type: "offer", sdp: message.sdp });
      {
        const answer = await state.pc.createAnswer();
        await state.pc.setLocalDescription(answer);
        await waitForIceGatheringComplete(state.pc);

        state.socket.send(
          JSON.stringify({
            type: "answer",
            sdp: state.pc.localDescription.sdp,
          }),
        );
      }
      break;

    case "participants":
      state.participants = message.participants || [];
      renderParticipants();
      break;

    case "chat":
      renderChatMessage({
        participantId: message.participantId || "",
        name: message.name || "Guest",
        text: message.message || "",
        sentAt: message.sentAt || "",
      });
      break;

    case "error":
      throw new Error(message.message || "server error");

    default:
      console.warn("Ignoring unknown signal", message);
  }
}

async function startInitialOffer() {
  const offer = await state.pc.createOffer();
  await state.pc.setLocalDescription(offer);
  await waitForIceGatheringComplete(state.pc);

  state.socket.send(
    JSON.stringify({
      type: "offer",
      sdp: state.pc.localDescription.sdp,
    }),
  );
}

function handleRemoteTrack(event) {
  const [stream] = event.streams;
  if (!stream || state.remoteStreams.has(stream.id)) {
    return;
  }

  const audio = document.createElement("audio");
  audio.autoplay = true;
  audio.playsInline = true;
  audio.srcObject = stream;
  audio.dataset.streamId = stream.id;

  state.remoteStreams.set(stream.id, audio);
  remoteAudioRoot.appendChild(audio);
}

function handleConnectionStateChange() {
  if (!state.pc) {
    return;
  }

  switch (state.pc.connectionState) {
    case "connected":
      setStatus(
        "Connected",
        state.muted ? "Connected — microphone muted." : "Connected — microphone live.",
        "connected",
      );
      break;
    case "connecting":
      setStatus("Connecting", "Connecting media…", "connecting");
      break;
    case "failed":
    case "closed":
      setStatus("Disconnected", "The voice connection ended.", "idle");
      disconnect(false);
      break;
    default:
      break;
  }
}

function renderParticipants() {
  participantList.replaceChildren();
  participantCount.textContent = String(state.participants.length);

  for (const participant of state.participants) {
    const item = document.createElement("li");
    const name = document.createElement("span");
    name.textContent = participant.name;

    const badge = document.createElement("span");
    badge.className = "participant-tag";
    badge.textContent = participant.id === state.participantId ? "You" : "Live";

    item.append(name, badge);
    participantList.appendChild(item);
  }
}

function disconnect(sendLeave = true) {
  if (sendLeave && state.socket && state.socket.readyState === WebSocket.OPEN) {
    state.socket.send(JSON.stringify({ type: "leave" }));
  }

  if (state.socket) {
    state.socket.close();
  }

  if (state.pc) {
    state.pc.getSenders().forEach((sender) => sender.track?.stop());
    state.pc.close();
  }

  if (state.localStream) {
    state.localStream.getTracks().forEach((track) => track.stop());
  }

  for (const audio of state.remoteStreams.values()) {
    audio.remove();
  }

  state.socket = null;
  state.pc = null;
  state.localStream = null;
  state.remoteStreams.clear();
  state.participantId = "";
  state.participants = [];
  state.muted = false;
  state.signalingQueue = Promise.resolve();
  muteButton.textContent = "Mute";
  chatList.replaceChildren();

  renderParticipants();
  setConnectedUI(false);
  setStatus("Disconnected", "Not connected.", "idle");
}

function setConnectedUI(connected) {
  connectButton.disabled = connected;
  disconnectButton.disabled = !connected;
  muteButton.disabled = !connected;
  nameInput.disabled = connected;
  roomInput.disabled = connected;
  chatInput.disabled = !connected;
  chatSendButton.disabled = !connected;

  if (connected) {
    chatInput.focus();
  }
}

function setStatus(label, message, stateName) {
  statusText.textContent = message;
  statusDot.classList.remove("connected", "connecting");
  if (stateName === "connected" || stateName === "connecting") {
    statusDot.classList.add(stateName);
  }
  statusDot.setAttribute("aria-label", label);
}

function webSocketURL() {
  const protocol = window.location.protocol === "https:" ? "wss:" : "ws:";
  return `${protocol}//${window.location.host}/ws`;
}

function waitForSocketOpen(socket) {
  if (socket.readyState === WebSocket.OPEN) {
    return Promise.resolve();
  }

  return new Promise((resolve, reject) => {
    const cleanup = () => {
      socket.removeEventListener("open", onOpen);
      socket.removeEventListener("error", onError);
    };

    const onOpen = () => {
      cleanup();
      resolve();
    };

    const onError = (event) => {
      cleanup();
      reject(event);
    };

    socket.addEventListener("open", onOpen, { once: true });
    socket.addEventListener("error", onError, { once: true });
  });
}

function waitForIceGatheringComplete(pc) {
  if (pc.iceGatheringState === "complete") {
    return Promise.resolve();
  }

  return new Promise((resolve) => {
    const handleStateChange = () => {
      if (pc.iceGatheringState === "complete") {
        pc.removeEventListener("icegatheringstatechange", handleStateChange);
        resolve();
      }
    };

    pc.addEventListener("icegatheringstatechange", handleStateChange);
  });
}

function renderChatMessage(entry) {
  if (!entry.text) {
    return;
  }

  const item = document.createElement("li");
  item.className = "chat-item";

  const mine = entry.participantId !== "" && entry.participantId === state.participantId;
  if (mine) {
    item.classList.add("mine");
  }

  const meta = document.createElement("div");
  meta.className = "chat-meta";

  const author = document.createElement("span");
  author.className = "chat-author";
  author.textContent = mine ? "You" : entry.name;

  const timestamp = document.createElement("time");
  timestamp.className = "chat-time";
  if (entry.sentAt) {
    timestamp.dateTime = entry.sentAt;
  }
  timestamp.textContent = formatChatTime(entry.sentAt);

  const message = document.createElement("p");
  message.className = "chat-text";
  message.textContent = entry.text;

  meta.append(author, timestamp);
  item.append(meta, message);
  chatList.appendChild(item);

  while (chatList.children.length > 200) {
    chatList.firstElementChild?.remove();
  }

  chatList.scrollTop = chatList.scrollHeight;
}

function formatChatTime(value) {
  const fallback = () =>
    new Date().toLocaleTimeString([], {
      hour: "2-digit",
      minute: "2-digit",
    });

  if (!value) {
    return fallback();
  }

  const parsed = new Date(value);
  if (Number.isNaN(parsed.getTime())) {
    return fallback();
  }

  return parsed.toLocaleTimeString([], {
    hour: "2-digit",
    minute: "2-digit",
  });
}
