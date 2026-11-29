package chunkDb

import (
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/forceu/gokapi/internal/storage/chunking/chunkLocation"
)

var chunkStorage = make(map[string]chunkItem)
var chunkMutex sync.RWMutex
var runGcOnce = sync.Once{}

const timeChunkWithoutUpload = time.Hour * 2

type chunkItem struct {
	Uuid          string
	FileRequestId string
	FileSize      int64
	Expiry        int64
	UserId        int
}

func New(uuid string, userId int, fileSize int64, filerequestId string) {
	chunkMutex.Lock()
	chunkStorage[uuid] = chunkItem{
		Uuid:          uuid,
		FileRequestId: filerequestId,
		FileSize:      fileSize,
		UserId:        userId,
		Expiry:        time.Now().Add(timeChunkWithoutUpload).Unix(),
	}
	chunkMutex.Unlock()
	runGcOnce.Do(func() { go cleanUp(true) })
}

func IsValid(uuid string, userId int, filerequestId string) bool {
	chunkMutex.RLock()
	defer chunkMutex.RUnlock()
	chunk, ok := chunkStorage[uuid]
	if !ok {
		return false
	}
	if chunk.UserId != userId {
		return false
	}
	if chunk.FileRequestId != filerequestId {
		return false
	}
	chunk.Expiry = time.Now().Add(timeChunkWithoutUpload).Unix()
	chunkStorage[uuid] = chunk
	return true
}

func deleteChunkFile(id string) error {
	if id == "" {
		return nil
	}
	if !chunkLocation.ChunkFileExists(id) {
		return nil
	}
	return os.Remove(chunkLocation.GetFilePath(id))
}

func Complete(uuid string) {
	chunkMutex.Lock()
	delete(chunkStorage, uuid)
	chunkMutex.Unlock()
}

func cleanUp(isPeriodic bool) {
	chunkMutex.Lock()
	for id, chunk := range chunkStorage {
		now := time.Now().Unix()
		if chunk.Expiry < now {
			delete(chunkStorage, id)
			err := deleteChunkFile(id)
			if err != nil {
				fmt.Println(err)
			}
		}
	}
	chunkMutex.Unlock()

	if isPeriodic {
		go func() {
			time.Sleep(time.Hour * 1)
			cleanUp(true)
		}()
	}
}
