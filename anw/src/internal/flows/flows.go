// Package flows turns labelled network-flow datasets into the scalar
// readings an ANW sensor produces. Labels are only used for scoring.
package flows

import (
	"bufio"
	"encoding/csv"
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
)

// Sample is one flow: numeric features plus its ground-truth label.
type Sample struct {
	Feats  []float64
	Attack bool
}

// Translator projects a multi-dimensional flow vector into a 1D
// scalar for ANW's Sensor.Read() using unsupervised per-feature robust
// z-scores (median + MAD) calibrated strictly on the node's own warmup
// window (zero labels).
type Translator struct {
	Samples    []Sample
	WarmupN    int
	idx        int
	calibrated bool
	med        []float64
	scale      []float64
	baseTop    float64
	Last       Sample
}

func (ft *Translator) topZ(feats []float64) float64 {
	zs := make([]float64, len(feats))
	for j, x := range feats {
		z := math.Abs(x-ft.med[j]) / ft.scale[j]
		if z > 20.0 {
			z = 20.0
		}
		zs[j] = z
	}
	sort.Slice(zs, func(a, b int) bool { return zs[a] > zs[b] })
	k := 5
	if len(zs) < k {
		k = len(zs)
	}
	sum := 0.0
	for j := 0; j < k; j++ {
		sum += zs[j]
	}
	return sum / float64(k)
}

func (ft *Translator) calibrate(vecs [][]float64) {
	if len(vecs) == 0 {
		return
	}
	d := len(vecs[0])
	ft.med = make([]float64, d)
	ft.scale = make([]float64, d)
	col := make([]float64, len(vecs))
	dev := make([]float64, len(vecs))
	for j := 0; j < d; j++ {
		for i := range vecs {
			col[i] = vecs[i][j]
		}
		sort.Float64s(col)
		m := col[len(col)/2]
		ft.med[j] = m
		for i := range vecs {
			dev[i] = math.Abs(vecs[i][j] - m)
		}
		sort.Float64s(dev)
		mad := 1.4826 * dev[len(dev)/2]
		if mad < 0.25 {
			mad = 0.25
		}
		ft.scale[j] = mad
	}
	tops := make([]float64, len(vecs))
	for i, v := range vecs {
		tops[i] = ft.topZ(v)
	}
	sort.Float64s(tops)
	ft.baseTop = tops[int(0.90*float64(len(tops)-1))]
	if ft.baseTop < 1.0 {
		ft.baseTop = 1.0
	}
	ft.calibrated = true
}

func (ft *Translator) Read() float64 {
	if len(ft.Samples) == 0 {
		return 10.0
	}
	i := ft.idx
	if i >= len(ft.Samples) {
		i = len(ft.Samples) - 1
	}
	s := ft.Samples[i]
	ft.Last = s
	ft.idx++

	if !ft.calibrated {
		if ft.idx >= ft.WarmupN {
			vecs := make([][]float64, ft.WarmupN)
			for k := 0; k < ft.WarmupN; k++ {
				vecs[k] = ft.Samples[k].Feats
			}
			ft.calibrate(vecs)
		}
		return 10.0
	}

	topMean := ft.topZ(s.Feats)
	if topMean <= ft.baseTop {
		return 10.0
	}
	return 10.0 * (1.0 + (topMean-ft.baseTop)/ft.baseTop)
}

func LoadUNSW(path string, maxNormal, maxAttack int) (normal []Sample, attack []Sample, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()

	r := csv.NewReader(bufio.NewReaderSize(f, 1<<20))
	if _, err := r.Read(); err != nil {
		return nil, nil, err
	}
	// Numeric columns in UNSW-NB15 (skipping id=0 and categorical 2,3,4 and label 43,44):
	numCols := []int{1, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, 33, 34, 35, 36, 37, 38, 39, 40, 41, 42}
	for len(normal) < maxNormal || len(attack) < maxAttack {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil || len(row) < 45 {
			continue
		}
		lbl, _ := strconv.Atoi(strings.TrimSpace(row[len(row)-1]))
		feats := make([]float64, len(numCols))
		for idx, c := range numCols {
			v, _ := strconv.ParseFloat(row[c], 64)
			if v < 0 {
				v = 0
			}
			feats[idx] = math.Log1p(v)
		}
		fs := Sample{Feats: feats, Attack: lbl == 1}
		if fs.Attack {
			if len(attack) < maxAttack {
				attack = append(attack, fs)
			}
		} else {
			if len(normal) < maxNormal {
				normal = append(normal, fs)
			}
		}
	}
	return normal, attack, nil
}

func LoadNSL(path string, maxNormal, maxAttack int) (normal []Sample, attack []Sample, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	// Numeric columns in NSL-KDD (skipping protocol/service/flag 1,2,3 and labels 41,42):
	var numCols []int
	for c := 0; c < 41; c++ {
		if c == 1 || c == 2 || c == 3 {
			continue
		}
		numCols = append(numCols, c)
	}
	for sc.Scan() {
		if len(normal) >= maxNormal && len(attack) >= maxAttack {
			break
		}
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		row := strings.Split(line, ",")
		if len(row) < 42 {
			continue
		}
		isAtk := row[len(row)-2] != "normal"
		feats := make([]float64, len(numCols))
		for idx, c := range numCols {
			v, _ := strconv.ParseFloat(row[c], 64)
			if v < 0 {
				v = 0
			}
			feats[idx] = math.Log1p(v)
		}
		fs := Sample{Feats: feats, Attack: isAtk}
		if isAtk {
			if len(attack) < maxAttack {
				attack = append(attack, fs)
			}
		} else {
			if len(normal) < maxNormal {
				normal = append(normal, fs)
			}
		}
	}
	return normal, attack, sc.Err()
}
