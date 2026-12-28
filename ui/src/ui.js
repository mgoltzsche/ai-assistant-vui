import { chat } from "./gen/types.js";

let chatHistory = [];

const messageInput = document.getElementById('message-input');
const sendButton = document.getElementById('send-button');
const chatHistoryElement = document.getElementById('chat-history');

function encodeHtmlEntities(text) {
  return text.replace(/[\u00A0-\u9999<>\&]/g, i => '&#'+i.charCodeAt(0)+';');
}

function addMessageToChat(role, text) {
  if (!text.trim()) return;
  text = encodeHtmlEntities(text);
  const messageDiv = document.createElement('div');
  messageDiv.className = `message ${role.toLowerCase()}`;
  const label = role ? `<strong>${role}:</strong> ` : '';
  messageDiv.innerHTML = `${label}${text}`;
  chatHistoryElement.appendChild(messageDiv);
  chatHistoryElement.scrollTop = chatHistoryElement.scrollHeight;
}

function roleLabel(role) {
  // protobufjs maps enum numbers back to names, e.g. 2 -> "ROLE_ASSISTANT".
  // Strip the "ROLE_" prefix to keep the UI text clean. Inbound utterances
  // may omit the role, which decodes to ROLE_UNSPECIFIED: return "" so the
  // label is skipped.
  const name = chat.Role[role];
  if (!name || name === 'ROLE_UNSPECIFIED') return '';
  return name.replace(/^ROLE_/, '');
}

function sendTextMessage(text, websocket) {
  if (!text.trim()) return;

  websocket.send({ utterance: { text } });

  messageInput.value = '';
}

function setupUIEventHandlers(websocket) {
  sendButton.addEventListener('click', () => {
    sendTextMessage(messageInput.value, websocket);
  });
  messageInput.addEventListener('keypress', (e) => {
    if (e.key === 'Enter') {
      sendTextMessage(messageInput.value, websocket);
    }
  });
  addEventListener("resize", () => {
    chatHistoryElement.scrollTop = chatHistoryElement.scrollHeight;
  })
}

function setupWebsocketMessageHandling(websocket, player, onIntroComplete) {
  websocket.onmessage = (msg) => {
    // pbjs static-module exposes the active oneof member as the virtual
    // property `kind`, holding the member's name ("utterance",
    // "snapcastClientConfig") or undefined when none is set.
    switch (msg.kind) {
      case "utterance": {
        const u = msg.utterance;
        // protobufjs defaults bytes fields to a truthy empty Uint8Array
        // (pbjs runs without --null-defaults/--null-semantics), so check
        // .length: a plain truthiness test would call playRiffWave() on
        // text-only messages and throw "Invalid RIFF header".
        if (u.role === chat.Role.ROLE_ASSISTANT && u.audio?.length) {
          player.playRiffWave(u.audio);
        }
        if (u.text) {
          addMessageToChat(roleLabel(u.role), u.text);
        }
        break;
      }
      case "interrupt":
        // A newer request was accepted: drop the speech retained on pause.
        player.discard();
        // Whatever intro was playing got superseded by that request: there
        // is no intro left to hold interruptions back for.
        onIntroComplete();
        break;
      case "resume":
        // The interruption didn't become a command: continue the interrupted speech.
        player.resume();
        break;
      case "introComplete":
        // The intro greeting has been spoken: interruptions are allowed again.
        onIntroComplete();
        break;
      case "snapcastClientConfig":
        // The browser ignores the snapcast client config: it is meant for
        // native clients, which use it to configure the local snapclient.
        console.debug("ignoring snapcast client config");
        break;
      default:
        // Forward compatibility: ignore (but log) unknown kinds.
        console.debug("ignoring message kind:", msg.kind ?? "<empty>");
    }
  };
}

export function setupUI(websocket, player, onIntroComplete = () => {}) {
  setupUIEventHandlers(websocket);
  setupWebsocketMessageHandling(websocket, player, onIntroComplete);
}
