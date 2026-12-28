package main

import (
	"encoding/json"
	"fmt"
	"net/http"

	ncm "github.com/XiaoMengXinX/NeteaseCloudMusic-Audio-Recognize-Reverse"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
)

var recognizeClient = &ncm.Client{HTTP: pluginsdk.NewHTTPClient()}

// recognizer 实现 pluginsdk.Recognizer。
type recognizer struct{}

func (recognizer) Recognize(c *pluginsdk.Context, audio []byte, _ string) (*pluginsdk.Ref, error) {
	ctx, cancel := c.CallContext()
	defer cancel()
	response, err := recognizeClient.Recognize(ctx, audio)
	if err != nil {
		return nil, err
	}
	if response.Code != http.StatusOK {
		return nil, pluginsdk.Fail(pluginsdk.CodeInternal, fmt.Sprintf("识曲接口返回错误码 %d", response.Code))
	}
	var data struct {
		Result []struct {
			Song struct {
				ID int `json:"id"`
			} `json:"song"`
		} `json:"result"`
	}
	if len(response.Data) != 0 {
		if err := json.Unmarshal(response.Data, &data); err != nil {
			return nil, err
		}
	}
	if len(data.Result) == 0 || data.Result[0].Song.ID <= 0 {
		return nil, pluginsdk.Fail(pluginsdk.CodeNoResult, "识别失败，可能是录音时间太短")
	}
	return songRef(data.Result[0].Song.ID), nil
}
