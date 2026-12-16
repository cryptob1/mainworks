# From engineering teams to software factories

A standalone presentation about Mainworks. The four stages follow one invoice download from manual work to pairing, engineer-started loops and a software factory. Slides 4 and 5 show the same three results before and after the Coordinator takes over. Each result triggers work according to the team’s rules. The monthly merge figures are illustrative. The enterprise rollout slides cover access, required evidence and a small pilot. The film remains an optional final slide. The film illustrates a project with AI visual QA, evidence capture and release checks configured. The film uses the Kokoro af_heart synthetic English voice and an original synthesized score. Claude Code created the original deck and animation. Codex revised the narrative, visuals and narration.

The trigger-and-loop framing draws on [Lauren Tan’s conversation with Matt Palmer](https://www.youtube.com/watch?v=7_kbBlaCQ9k). The Coordinator and invoice examples illustrate how Mainworks applies that idea.

## Edit the film

The film opens with one engineer directing many changes. It traces four stages of engineering by showing who starts the next step, from a person to the Coordinator. Each paragraph in `story.txt` corresponds to one scene in `movie.html`. Each line gets its own spoken take and caption. Short pauses separate lines, and the renderer blends the scenes during the longer breaks. After timing changes, check the duration in `index.html` and `slides.cjs` and the playback checks in `check.cjs`.

## Build

From a private output folder with kokoro-v1.0.onnx and voices-v1.0.bin from [Kokoro ONNX](https://github.com/thewh1teagle/kokoro-onnx/releases/tag/model-files-v1.0) and the deck’s original manual.jpg, point STORY to this source directory. Install kokoro-onnx==0.6.1, soundfile and python-pptx in a Python environment. Node must resolve Playwright and /usr/bin/chromium must be installed. The encoder uses FFmpeg with libx264.

```sh
python "$STORY/narrate.py"
node "$STORY/render.cjs" --preview
cp scene-00.jpg poster.jpg
node "$STORY/render.cjs"
mkdir -p web
cp "$STORY/index.html" "$STORY/story.txt" manual.jpg poster.jpg story.mp4 story.vtt web/
# Serve web at http://127.0.0.1:19748/ with byte range support
```

With the server running, in a second terminal in the same output folder, run the browser checks and export the presentation.

```sh
node "$STORY/check.cjs" http://127.0.0.1:19748/
node "$STORY/slides.cjs" http://127.0.0.1:19748/
python "$STORY/package.py"
cp Mainworks.pptx web/
```

Publish only the web directory using a server that supports byte ranges. The PowerPoint keeps slide layouts as images with the film embedded as a video object. To change slide content, edit index.html and export again.
