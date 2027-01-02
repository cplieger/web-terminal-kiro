# Features

This page lists what the terminal supports on desktop and on touch, for readers checking whether their programs will work in it.

## A faithful terminal

The terminal comes from [web-terminal-engine](https://github.com/cplieger/web-terminal-engine). It shows kiro-cli's own screen as real browser text, so scrolling and text selection work the way they do on any web page.

- 16, 256 and 24-bit color, every text style including bold, italic, underline, reverse and strikethrough, box drawing, and wide CJK characters.
- Mouse support and clickable links that programs send over `OSC 8`. Bare addresses are turned into links too.
- Desktop notifications and progress indicators that programs send over `OSC 9` and `OSC 9;4`, program status over `OSC 7501`, and program resume reports over `OSC 7577`, which bring each tab's conversation back after a restart.
- Full-screen programs such as `vim`, `htop`, `less` and `man` run on their own screen, and your history comes back when they exit.
- Bracketed paste, a choice of cursor styles, the Kitty keyboard protocol, and clipboard writes from command-line programs over `OSC 52`.
- Notification sounds: kiro-cli's tones play in the browser, sent as notes over DEC's Play Sound sequence (`DECPS`) rather than as audio. Sound starts after a key press other than Esc, a click or a tap on the page, and again after each time the browser pauses the page's audio.

## Made for touch

The page comes from [web-terminal-ui](https://github.com/cplieger/web-terminal-ui).

- Several tabs that you open, close and drag to reorder, plus a tab switcher you swipe on a phone.
- A two-pane split view. The split button in the tab row shows two sessions side by side with a divider you drag. Right-click or long-press a tab to snap it to either side, or drag it onto one half of the screen. The layout survives a reload. Each device has its own, so a split on the computer leaves the phone as it is, and the tabs themselves are the same on all of them.
- A page address for every tab, named after the tab's kiro-cli session id, so you can bookmark a conversation, paste it into another browser tab, or step through the tabs you looked at with the back and forward buttons. A tab has a random name until its kiro-cli session starts, after sign-in, and the address switches to the session id then. A split puts both tabs in the address, and editing it shows any two open tabs side by side. A restart keeps every address, because the tabs come back under the same names, so a bookmarked conversation opens again. An address for a conversation that was closed, or whose kiro-cli record is gone, keeps the current tab and says the tab is no longer open. It does not start that conversation.
- The browser tab's title starts with the title of the tab you are looking at, followed by the app's name. The tab's title is the name you gave the tab. If you gave none, it is the name you gave the conversation in kiro-cli, for example with `/sessions rename kitchen lights`. Without either it is kiro-cli's own name for the conversation, once it has one: `fix build · Sénéchal for Kiro`.
- An on-screen key bar for keys a phone keyboard lacks: Tab, Esc, the arrows, Enter, and a Ctrl key that stays pressed for the next letter.
- Native text selection, copy and paste, and a menu on long-press or right-click.
- In kiro-cli's full-screen mode, a plain drag selects text and copies it to your clipboard.
- When a program holds the mouse, such as kiro-cli's full-screen mode, hold Shift while you drag to select text in the browser, then copy it with Ctrl+Shift+C or the menu.
- Paste an image, and the page uploads it and types its path for kiro-cli to attach. [Uploads](configuration.md#uploads) has the details.
- Typing shows on screen before the server answers, so it feels instant over a slow link.
- Tap the terminal to focus it. A button returns to the bottom and follows new output again.
- A status dot on each tab shows whether its session is working, done, failed or waiting for your answer. The waiting dot clears once the question is answered, denied or cancelled, including a question raised by a workflow step or a subagent.
- Input methods for composed characters, keyboard access, themes and reduced motion.
- A screen reader reads a long paste's progress once, when it starts, while the count keeps moving on screen. If you cancel the paste, it reads "Paste cancelled". A failed start, or a tab that cannot be opened, closed, renamed or moved, is read at once, ahead of anything else, and its error toast stays until you dismiss it.

## Recovery after sleep and dropped connections

- The page reconnects on its own and replays the screen and history after a laptop sleeps, the network drops, or a proxy times out.
- Typing sent during an outage is delivered on reconnect, with nothing lost or doubled, and a restarted server is detected and the page resyncs.
- iOS often reclaims the memory of a tab in the background, which reloads the page when you come back. The sessions live on the server and each tab's recent lines are kept on the device, so the page asks only for what you missed. [Security](hardening.md#stored-scrollback) covers what that stores.

## kiro-cli features in the browser

The page drives kiro-cli's own terminal screen, so a feature kiro-cli shows on that screen works without any wiring in this app. That includes queue steering with `Ctrl+S`, goal runs with `/goal` and turn rewind with `/rewind`. On a phone, press Ctrl on the key bar, then the letter.

KMUX, kiro-cli's screen for several chats of one project, opens inside a tab with `/kmux`. A swipe or the mouse wheel scrolls the pane you tapped or clicked last, so tap a pane first. After a restart, a tab that was in KMUX opens a fresh chat, and the KMUX project stays on disk.
