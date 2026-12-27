// The hero picture, drawn by one fragment shader on a canvas behind the hero.
// It is the figure's own drawing (the SVG in the page) given a material:
// nshc at the root, a trunk up to one bar, a tube from the bar to each cloud.
// The SVG stays in the page and is what shows without WebGL or JavaScript.
//
// Everything is laid out in the SVG's units (560 wide); the stage element in
// the page says where those units sit, so the HTML labels and the shader
// agree at any size.

const FRAG = `
precision highp float;
uniform vec2 uRes;       // canvas, device pixels
uniform float uDpr, uT, uDark, uHome;
uniform vec4 uBox;       // the stage in CSS pixels: x, y, width, height
uniform vec3 uPtr;       // pointer in CSS pixels, z = 1 while over the hero

const vec3 CITRUS = vec3(.70, .90, .26);
const float TUBE = 11.;

float h21(vec2 p){ p = fract(p * vec2(127.1, 311.7)); p += dot(p, p + 34.45); return fract(p.x * p.y); }
float vn(vec2 p){ vec2 i = floor(p), f = fract(p); f = f * f * (3. - 2. * f);
  return mix(mix(h21(i), h21(i + vec2(1, 0)), f.x), mix(h21(i + vec2(0, 1)), h21(i + vec2(1, 1)), f.x), f.y); }
float fbm(vec2 p){ return .55 * vn(p) + .3 * vn(p * 2.1 + 5.) + .15 * vn(p * 4.3 + 11.); }
float smin(float a, float b, float k){ float h = clamp(.5 + .5 * (b - a) / k, 0., 1.); return mix(b, a, h) - k * h * (1. - h); }
float seg(vec2 p, vec2 a, vec2 b){ vec2 pa = p - a, ba = b - a; return length(pa - ba * clamp(dot(pa, ba) / dot(ba, ba), 0., 1.)); }
// A quarter circle of radius r round c, in the quadrant s points to.
float arc(vec2 p, vec2 c, float r, vec2 s){ vec2 v = (p - c) * s; return (v.x >= 0. && v.y >= 0.) ? abs(length(v) - r) : 1e4; }
vec4 over(vec4 top, vec4 under){ return top + under * (1. - top.a); }

// A cloud round the origin: three lobes on a flat base, about 118 by 86.
float sdCloud(vec2 p){
  float d = length(p - vec2(-30., 8.)) - 26.;
  d = smin(d, length(p - vec2(-4., -12.)) - 34., 8.);
  d = smin(d, length(p - vec2(30., 4.)) - 29., 8.);
  vec2 b = abs(p - vec2(0., 20.)) - vec2(38., 1.);
  float box = length(max(b, 0.)) + min(max(b.x, b.y), 0.) - 20.;
  return smin(d, box, 6.);
}
vec2 cloudAt(float i){ return vec2(74. + 136. * i + (i > 2.5 ? 4. : 0.), 100.); }

// The three branches, the bar and the trunk, as one tube.
float sdTubes(vec2 q){
  float d = seg(q, vec2(74., 130.), vec2(74., 251.));
  d = min(d, arc(q, vec2(108., 251.), 34., vec2(-1., 1.)));
  d = min(d, seg(q, vec2(108., 285.), vec2(312., 285.)));
  d = min(d, arc(q, vec2(312., 251.), 34., vec2(1., 1.)));
  d = min(d, seg(q, vec2(346., 130.), vec2(346., 251.)));
  d = smin(d, seg(q, vec2(210., 130.), vec2(210., 285.)), 16.);
  d = smin(d, seg(q, vec2(280., 285.), vec2(280., 3000.)), 16.);
  return d - TUBE;
}
// The branch that is planned: the same turn, to the fourth cloud.
float ghostPath(vec2 q){
  float d = seg(q, vec2(486., 136.), vec2(486., 251.));
  d = min(d, arc(q, vec2(452., 251.), 34., vec2(1., 1.)));
  return min(d, seg(q, vec2(452., 285.), vec2(362., 285.)));
}
float sdRoot(vec2 q){ return seg(q, vec2(222., 385.), vec2(338., 385.)) - 26.; }

// One light, up and to the left; y grows downward.
const vec3 L = vec3(-.42, -.60, .68);

// soft is 1 for a broad face that carries a label: it stays light enough to read on.
vec3 citrus(vec3 n, float h, float glow, float soft){
  float diff = max(dot(n, L), 0.);
  vec3 col = mix(mix(vec3(.20, .34, .02), vec3(.46, .68, .07), soft), mix(vec3(.58, .80, .10), vec3(.70, .90, .24), soft), smoothstep(.05, .95, diff));
  col = mix(col, vec3(.80, .96, .36), smoothstep(.55, 1., diff) * .7);
  // A soft box overhead, seen in the tube.
  col += vec3(.95, 1., .80) * smoothstep(.22, 0., abs(n.y + n.x * .35 + .5)) * .32 * h;
  col += vec3(1.) * pow(diff, 46.) * .75;
  col *= mix(mix(.50, .78, soft), 1., smoothstep(0., .55, h));
  col += vec3(.86, 1., .50) * glow;
  return col;
}

vec3 glass(vec3 n, float h, vec2 q){
  float diff = max(dot(n, L), 0.);
  float w = fbm(q * .018 + vec2(uT * .025, 0.));
  float fold = sin(n.x * 3.1 - n.y * 4.4 + w * 6.5 + uT * .09) * .5 + .5;
  float spec = pow(diff, 30.);
  float edge = 1. - h;
  vec3 col;
  if (uDark > .5) {
    float ch = smoothstep(.35, 1., fold);
    col = mix(vec3(.17, .185, .225), vec3(.60, .64, .72), ch * ch * edge + .16 * diff);
    col += vec3(.90, .94, 1.) * spec * .65;
    col += vec3(.60, .66, .76) * smoothstep(.25, 0., abs(n.y + .62)) * edge * .5;
    col = mix(col, CITRUS * .55, smoothstep(.62, .80, fbm(q * .013 + vec2(17., uT * .02))) * edge * .45);
    col *= mix(.72, 1., smoothstep(0., .35, h));
  } else {
    float ch = smoothstep(.12, .95, fold);
    col = mix(vec3(.985, .988, .995), mix(vec3(.60, .63, .70), vec3(.98, .985, .99), ch), edge);
    col += vec3(1.) * spec * .5;
    col = mix(col, vec3(.74, .88, .42), smoothstep(.64, .82, fbm(q * .013 + vec2(17., uT * .02))) * edge * .35);
    col *= mix(.80, 1., smoothstep(0., .30, h));
  }
  return col;
}

// The dot field. A wave of citrus leaves the root now and then, as a deploy does.
vec4 dots(vec2 p, vec2 root, float s){
  const float cell = 15.;
  vec2 id = floor(p / cell), c = (id + .5) * cell;
  float patch_ = smoothstep(.40, .72, vn(id * .055 + vec2(2., uT * .010)));
  float fine = vn(id * .33 + 9.);
  float rad = cell * (.05 + .26 * patch_ * fine);
  float near = uPtr.z * exp(-dot(c - uPtr.xy, c - uPtr.xy) / 12000.);
  rad += cell * .13 * near;
  float rr = length(c - root);
  float wave = pow(.5 + .5 * sin(rr * .020 / max(s, .4) - uT * 1.1), 40.) * smoothstep(900., 120., rr / max(s, .4));
  float lit = wave * smoothstep(.35, .7, fine) * smoothstep(.2, .6, patch_);
  rad += cell * .07 * lit;
  float a = smoothstep(rad + .7, rad - .7, length(p - c));
  // Beside the copy the field stays faint. Where the copy runs full width
  // (the picture is below it), the field opens only round the picture.
  float beside = uBox.x > 240. ? mix(.10, 1., smoothstep(uBox.x - 150., uBox.x + 10., p.x)) : mix(.06, 1., smoothstep(uBox.y - 90., uBox.y + 40., p.y));
  float fade = smoothstep(0., 120., p.y) * smoothstep(0., 90., uRes.y / uDpr - p.y);
  float o = (uDark > .5 ? .32 : .38) * (.30 + .70 * patch_ + near) * beside * fade * a;
  vec3 col = uDark > .5 ? vec3(.74, .78, .82) : vec3(.34, .38, .46);
  float lo = mix(o, (uDark > .5 ? .9 : .85) * beside * fade * a, lit);
  col = mix(col, uDark > .5 ? CITRUS : vec3(.50, .74, .08), lit);
  return vec4(col * lo, lo);
}

void main(){
  vec2 p = vec2(gl_FragCoord.x, uRes.y - gl_FragCoord.y) / uDpr;   // CSS pixels, y down
  float s = uBox.z / 560.;
  vec2 q = (p - uBox.xy) / s;                                      // the figure's units
  float px = 1. / (s * uDpr);                                      // one device pixel, in those units
  vec2 root = uBox.xy + vec2(280., 385.) * s;

  vec4 col = dots(p, root, s);
  if (q.x > -60. && q.x < 620. && q.y > -20.) {
    const vec2 e = vec2(.6, 0.);
    float dT = sdTubes(q), dR = sdRoot(q);

    // What the shapes throw on the ground: a shadow, and under the tubes a little of their color.
    float dAll = min(dT, dR);
    for (int i = 0; i < 3; i++) dAll = min(dAll, sdCloud(q - cloudAt(float(i))));
    float dSh = min(sdTubes(q - vec2(5., 12.)), sdRoot(q - vec2(5., 12.)));
    for (int i = 0; i < 3; i++) dSh = min(dSh, sdCloud(q - vec2(5., 12.) - cloudAt(float(i))));
    float sh = smoothstep(20., -6., dSh) * (uDark > .5 ? .34 : .13);
    col = over(vec4(vec3(0.), sh), col);
    float halo = exp(-max(dT, 0.) / 16.) * (uDark > .5 ? .16 : .07);
    col = over(vec4((uDark > .5 ? CITRUS : vec3(.55, .78, .10)) * halo, halo), col);

    // The planned branch and cloud: a dashed line, nothing solid.
    vec2 cz = cloudAt(3.);
    float gp = ghostPath(q), gc = abs(sdCloud(q - cz));
    float dashP = step(.5, fract((q.x - q.y) / 13.));
    float ang = atan(q.y - cz.y, q.x - cz.x);
    float dashC = step(.5, fract(ang * 5.6));
    float g = max(smoothstep(1.3 + px, 1.3 - px, gp) * dashP, smoothstep(1.2 + px, 1.2 - px, gc) * dashC);
    vec3 gcol = uDark > .5 ? vec3(.55, .58, .66) : vec3(.52, .55, .62);
    col = over(vec4(gcol * g * .8, g * .8), col);
    float body = smoothstep(px, -px, sdCloud(q - cz)) * (uDark > .5 ? .05 : .35);
    col = over(vec4((uDark > .5 ? vec3(.6, .64, .72) : vec3(1.)) * body, body), col);

    // The tubes. Light runs up them from the root.
    if (dT < px) {
      vec2 gr = normalize(vec2(sdTubes(q + e.xy) - sdTubes(q - e.xy), sdTubes(q + e.yx) - sdTubes(q - e.yx)) + 1e-5);
      float x = clamp((dT + TUBE) / TUBE, 0., 1.);
      float h = sqrt(1. - x * x);
      vec3 n = normalize(vec3(gr * x, h + .06));
      float run = (520. - q.y) + abs(q.x - 280.);
      float pulse = pow(.5 + .5 * sin(run * .034 - uT * 1.9), 22.) * smoothstep(520., 380., q.y);
      float a = clamp(.5 - dT / px * .5, 0., 1.);
      col = over(vec4(citrus(n, h, pulse * .55 * h, 0.) * a, a), col);
    }

    // The root: what you type.
    if (dR < px) {
      vec2 gr = normalize(vec2(sdRoot(q + e.xy) - sdRoot(q - e.xy), sdRoot(q + e.yx) - sdRoot(q - e.yx)) + 1e-5);
      float t = clamp(-dR / 12., 0., 1.), x = 1. - t;
      float h = sqrt(1. - x * x);
      vec3 n = normalize(vec3(gr * x, h + .10));
      float a = clamp(.5 - dR / px * .5, 0., 1.);
      vec3 m = glass(n, h, q);
      m = mix(m, uDark > .5 ? vec3(.80, .84, .92) : vec3(.60, .63, .70), smoothstep(1.1, 0., abs(-dR - 2.2)) * (uDark > .5 ? .30 : .22));
      col = over(vec4(m * a, a), col);
    }

    // The clouds: frosted glass, and the one that answers this page in citrus.
    for (int i = 0; i < 3; i++) {
      vec2 c = cloudAt(float(i));
      vec2 r = q - c;
      bool home = abs(uHome - float(i)) < .5;
      if (!home && (abs(r.x) > 80. || abs(r.y) > 70.)) continue;
      float d = sdCloud(r);
      if (home) {
        float gl = exp(-max(d, 0.) / 20.) * (.26 + .08 * sin(uT * 1.3)) * (uDark > .5 ? 1. : .55);
        col = over(vec4(CITRUS * gl, gl), col);
      }
      if (d < px) {
        vec2 gr = normalize(vec2(sdCloud(r + e.xy) - sdCloud(r - e.xy), sdCloud(r + e.yx) - sdCloud(r - e.yx)) + 1e-5);
        float t = clamp(-d / 17., 0., 1.), x = 1. - t;
        float h = sqrt(1. - x * x);
        vec3 n = normalize(vec3(gr * x, h + .12));
        vec3 m = home ? citrus(n, h, 0., 1.) : glass(n, h, q);
        // A hairline just inside the rim, as cut glass has.
        float line = smoothstep(1.1, 0., abs(-d - 2.2)) * (home ? .0 : (uDark > .5 ? .30 : .22));
        m = mix(m, uDark > .5 ? vec3(.80, .84, .92) : vec3(.60, .63, .70), line);
        float a = clamp(.5 - d / px * .5, 0., 1.);
        col = over(vec4(m * a, a), col);
      }
    }
  }
  // The trunk goes into the ground: everything fades before the canvas ends.
  gl_FragColor = col * smoothstep(0., 84., uRes.y / uDpr - p.y);
}`;

const VERT = 'attribute vec2 a; void main(){ gl_Position = vec4(a, 0., 1.); }';
const HOMES = { aws: 0, cf: 1, docker: 2 };

function start(hero, figure, stage) {
  const canvas = document.createElement('canvas');
  canvas.className = 'hero-gl';
  canvas.setAttribute('aria-hidden', 'true');
  const gl = canvas.getContext('webgl', { alpha: true, premultipliedAlpha: true, antialias: false });
  if (!gl) return;
  const compile = (type, src) => {
    const sh = gl.createShader(type);
    gl.shaderSource(sh, src);
    gl.compileShader(sh);
    return gl.getShaderParameter(sh, gl.COMPILE_STATUS) ? sh : null;
  };
  const vs = compile(gl.VERTEX_SHADER, VERT), fs = compile(gl.FRAGMENT_SHADER, FRAG);
  if (!vs || !fs) return;
  const prog = gl.createProgram();
  gl.attachShader(prog, vs);
  gl.attachShader(prog, fs);
  gl.linkProgram(prog);
  if (!gl.getProgramParameter(prog, gl.LINK_STATUS)) return;
  gl.useProgram(prog);
  gl.bindBuffer(gl.ARRAY_BUFFER, gl.createBuffer());
  gl.bufferData(gl.ARRAY_BUFFER, new Float32Array([-1, -1, 3, -1, -1, 3]), gl.STATIC_DRAW);
  const a = gl.getAttribLocation(prog, 'a');
  gl.enableVertexAttribArray(a);
  gl.vertexAttribPointer(a, 2, gl.FLOAT, false, 0, 0);
  const u = Object.fromEntries(['uRes', 'uDpr', 'uT', 'uDark', 'uHome', 'uBox', 'uPtr'].map((n) => [n, gl.getUniformLocation(prog, n)]));

  hero.prepend(canvas);
  figure.classList.add('tree--gl');

  const still = matchMedia('(prefers-reduced-motion: reduce)').matches;
  const ptr = [0, 0, 0];
  let dpr = 1, seen = true, queued = 0;
  const t0 = performance.now();

  const draw = () => {
    queued = 0;
    const hr = hero.getBoundingClientRect(), sr = stage.getBoundingClientRect();
    gl.viewport(0, 0, canvas.width, canvas.height);
    gl.uniform2f(u.uRes, canvas.width, canvas.height);
    gl.uniform1f(u.uDpr, dpr);
    gl.uniform1f(u.uT, still ? 4 : (performance.now() - t0) / 1000);
    gl.uniform1f(u.uDark, document.documentElement.classList.contains('light') ? 0 : 1);
    gl.uniform1f(u.uHome, HOMES[figure.dataset.home] ?? -1);
    gl.uniform4f(u.uBox, sr.left - hr.left, sr.top - hr.top, sr.width, sr.height);
    gl.uniform3f(u.uPtr, ptr[0], ptr[1], ptr[2]);
    gl.drawArrays(gl.TRIANGLES, 0, 3);
    if (!still && seen) ask();
  };
  const ask = () => { if (!queued) queued = requestAnimationFrame(draw); };
  const size = () => {
    dpr = Math.min(devicePixelRatio || 1, 2);
    canvas.width = Math.max(1, Math.round(hero.clientWidth * dpr));
    canvas.height = Math.max(1, Math.round(hero.clientHeight * dpr));
    ask();
  };

  new ResizeObserver(size).observe(hero);
  new IntersectionObserver(([en]) => { seen = en.isIntersecting; if (seen) ask(); }).observe(hero);
  new MutationObserver(ask).observe(document.documentElement, { attributes: true, attributeFilter: ['class'] });
  new MutationObserver(ask).observe(figure, { attributes: true, attributeFilter: ['data-home'] });
  hero.addEventListener('pointermove', (ev) => {
    const r = hero.getBoundingClientRect();
    ptr[0] = ev.clientX - r.left; ptr[1] = ev.clientY - r.top; ptr[2] = 1;
    ask();
  });
  hero.addEventListener('pointerleave', () => { ptr[2] = 0; ask(); });
  size();
}

const figure = document.querySelector('[data-tree]');
const hero = figure && figure.closest('.hero');
const stage = figure && figure.querySelector('.tree__stage');
if (hero && stage) {
  try { start(hero, figure, stage); } catch { figure.classList.remove('tree--gl'); }
}
